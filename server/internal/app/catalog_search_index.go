package app

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"sort"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

const resourceSearchBackfillBatchSize = 200
const resourceSearchPostingBatchSize = 1500

type resourceSearchDocument struct {
	id   int64
	data Row
}

type resourceSearchPosting struct {
	term       string
	resourceID int64
	weight     int
}

func resourceSearchIndexMissing(err error) bool {
	var mysqlErr *mysql.MySQLError
	return errors.As(err, &mysqlErr) && mysqlErr.Number == 1146 &&
		(strings.Contains(mysqlErr.Message, "ts_resource_search_terms") ||
			strings.Contains(mysqlErr.Message, "ts_resource_search_state"))
}

// The resource rows and their terms commit together. The empty term marks
// complete documents even when none of their text yielded usable keywords.
func insertResourceSearchTerms(ctx context.Context, tx *sql.Tx, documents []resourceSearchDocument) error {
	postings := make([]resourceSearchPosting, 0, len(documents))
	for _, document := range documents {
		for term, weight := range catalogResourceSearchTerms(document.data) {
			postings = append(postings, resourceSearchPosting{term, document.id, weight})
		}
		postings = append(postings, resourceSearchPosting{"", document.id, 0})
	}
	sort.Slice(postings, func(i, j int) bool {
		if postings[i].term == postings[j].term {
			return postings[i].resourceID < postings[j].resourceID
		}
		return postings[i].term < postings[j].term
	})
	for len(postings) > 0 {
		count := min(len(postings), resourceSearchPostingBatchSize)
		values := make([]any, 0, count*3)
		groups := make([]string, 0, count)
		for _, posting := range postings[:count] {
			// Bind bytes so the lookup remains binary irrespective of connection collation.
			values = append(values, []byte(posting.term), posting.resourceID, posting.weight)
			groups = append(groups, "(?,?,?)")
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO ts_resource_search_terms(term,resource_id,weight) VALUES "+strings.Join(groups, ","), values...); err != nil {
			return err
		}
		postings = postings[count:]
	}
	return nil
}

func writeResourceSearchTerms(ctx context.Context, tx *sql.Tx, documents []resourceSearchDocument) error {
	if err := insertResourceSearchTerms(ctx, tx, documents); !resourceSearchIndexMissing(err) {
		return err
	}
	// Rolling deploys can serve legacy reads and writes until migration 016 runs.
	return nil
}

func updateResourceSearchTerms(tx *sql.Tx, id int64, data Row, replace bool) error {
	if replace {
		if _, err := tx.Exec("DELETE FROM ts_resource_search_terms WHERE resource_id=?", id); err != nil {
			if resourceSearchIndexMissing(err) {
				return nil
			}
			return err
		}
	}
	return writeResourceSearchTerms(context.Background(), tx, []resourceSearchDocument{{id, data}})
}

// backfillResourceSearchBatch owns the checkpoint and locks each source row
// before reading it, so a concurrent edit cannot leave the terms out of sync.
func (a *App) backfillResourceSearchBatch(ctx context.Context) (int, error) {
	tx, err := a.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	var cursor int64
	if err = tx.QueryRowContext(ctx, "SELECT last_resource_id FROM ts_resource_search_state WHERE id=1 FOR UPDATE").Scan(&cursor); err != nil {
		return 0, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,title,description,tags,url
		FROM ts_resources WHERE id>? ORDER BY id LIMIT ? FOR UPDATE`, cursor, resourceSearchBackfillBatchSize)
	if err != nil {
		return 0, err
	}
	lastID := cursor
	documents := make([]resourceSearchDocument, 0, resourceSearchBackfillBatchSize)
	for rows.Next() {
		var id int64
		var title, description, tags, url string
		if err = rows.Scan(&id, &title, &description, &tags, &url); err != nil {
			break
		}
		lastID = id
		documents = append(documents, resourceSearchDocument{id, Row{
			"title": title, "description": description, "tags": tags, "url": url,
		}})
	}
	_ = rows.Close()
	if err == nil {
		err = rows.Err()
	}
	scanned := len(documents)
	if err != nil || scanned == 0 {
		return 0, err
	}
	// Check markers after acquiring all source row locks so the fresh read
	// sees index writes by editors we may have waited for.
	marked, err := tx.QueryContext(ctx, `SELECT resource_id FROM ts_resource_search_terms
		WHERE term=X'' AND resource_id>? AND resource_id<=?`, cursor, lastID)
	if err != nil {
		return 0, err
	}
	indexed := make(map[int64]bool, scanned)
	for marked.Next() {
		var id int64
		if err = marked.Scan(&id); err != nil {
			break
		}
		indexed[id] = true
	}
	_ = marked.Close()
	if err == nil {
		err = marked.Err()
	}
	if err != nil {
		return 0, err
	}
	missing := documents[:0]
	for _, document := range documents {
		if !indexed[document.id] {
			missing = append(missing, document)
		}
	}
	if err = insertResourceSearchTerms(ctx, tx, missing); err != nil {
		return 0, err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE ts_resource_search_state SET last_resource_id=? WHERE id=1", lastID); err != nil {
		return 0, err
	}
	if len(missing) > 0 {
		if err = bumpCatalogVersion(tx); err != nil {
			return 0, err
		}
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return scanned, nil
}

// backfillResourceMetadataBatch uses a separate checkpoint so upgrading the
// metadata rules also revisits resources whose original search index is complete.
// Source locks precede reads and term writes, as they do in the regular indexer.
func (a *App) backfillResourceMetadataBatch(ctx context.Context) (int, error) {
	tx, err := a.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	var cursor int64
	if err = tx.QueryRowContext(ctx, "SELECT last_resource_id FROM ts_resource_search_state WHERE id=2 FOR UPDATE").Scan(&cursor); err != nil {
		// During a rolling upgrade the original indexer must keep working even
		// if migration 019 has not yet enabled this one-time metadata pass.
		if errors.Is(err, sql.ErrNoRows) || resourceSearchIndexMissing(err) {
			return 0, nil
		}
		return 0, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,title,description,tags,url,type
		FROM ts_resources WHERE id>? ORDER BY id LIMIT ? FOR UPDATE`, cursor, resourceSearchBackfillBatchSize)
	if err != nil {
		return 0, err
	}
	lastID := cursor
	documents := make([]resourceSearchDocument, 0, resourceSearchBackfillBatchSize)
	for rows.Next() {
		var id int64
		var title, description, tags, url, resourceType string
		if err = rows.Scan(&id, &title, &description, &tags, &url, &resourceType); err != nil {
			break
		}
		lastID = id
		documents = append(documents, resourceSearchDocument{id, Row{
			"title": title, "description": description, "tags": tags, "url": url, "type": resourceType,
		}})
	}
	_ = rows.Close()
	if err == nil {
		err = rows.Err()
	}
	scanned := len(documents)
	if err != nil || scanned == 0 {
		return 0, err
	}

	ids := make([]any, 0, scanned)
	placeholders := make([]string, 0, scanned)
	for _, document := range documents {
		data := document.data
		if str(data["type"]) != "website" {
			if _, urlErr := NormalizeResourceURL(str(data["url"]), "other"); urlErr == nil {
				tags := catalogMetadataTags(str(data["title"]), str(data["description"]), str(data["tags"]))
				if tags != str(data["tags"]) {
					if _, err = tx.ExecContext(ctx, "UPDATE ts_resources SET tags=? WHERE id=?", tags, document.id); err != nil {
						return 0, err
					}
					data["tags"] = tags
				}
			}
		}
		ids = append(ids, document.id)
		placeholders = append(placeholders, "?")
	}
	// Delete only locked resource IDs, not an ID range that could include an
	// earlier allocated but concurrently committed row.
	if _, err = tx.ExecContext(ctx, "DELETE FROM ts_resource_search_terms WHERE resource_id IN ("+strings.Join(placeholders, ",")+")", ids...); err != nil {
		return 0, err
	}
	if err = insertResourceSearchTerms(ctx, tx, documents); err != nil {
		return 0, err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE ts_resource_search_state SET last_resource_id=? WHERE id=2", lastID); err != nil {
		return 0, err
	}
	if err = bumpCatalogVersion(tx); err != nil {
		return 0, err
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return scanned, nil
}

func (a *App) RunResourceSearchIndex(ctx context.Context) {
	for ctx.Err() == nil {
		batchContext, cancel := context.WithTimeout(ctx, 8*time.Second)
		scanned, err := a.backfillResourceSearchBatch(batchContext)
		cancel()
		metadataContext, metadataCancel := context.WithTimeout(ctx, 8*time.Second)
		metadataScanned, metadataErr := a.backfillResourceMetadataBatch(metadataContext)
		metadataCancel()
		pause := 10 * time.Second
		if err != nil || metadataErr != nil {
			pause = 30 * time.Second
			if err != nil && !resourceSearchIndexMissing(err) && ctx.Err() == nil {
				log.Printf("search index: 本轮历史资源索引构建未完成（%T），将在下轮重试", err)
			}
			if metadataErr != nil && !resourceSearchIndexMissing(metadataErr) && ctx.Err() == nil {
				log.Printf("search index: 本轮历史资源标签更新未完成（%T），将在下轮重试", metadataErr)
			}
		} else if scanned == resourceSearchBackfillBatchSize || metadataScanned == resourceSearchBackfillBatchSize {
			pause = 500 * time.Millisecond
		}
		timer := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
