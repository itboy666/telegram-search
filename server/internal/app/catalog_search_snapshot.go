package app

import (
	"container/heap"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"sort"
	"strings"
	"time"
)

const searchWindowLimit = 5000

type searchCandidate struct {
	id        int64
	relevance int
	score     float64
}
type searchCandidateHeap []searchCandidate

func (h searchCandidateHeap) Len() int           { return len(h) }
func (h searchCandidateHeap) Less(i, j int) bool { return searchCandidateBefore(h[j], h[i]) }
func (h searchCandidateHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *searchCandidateHeap) Push(value any)    { *h = append(*h, value.(searchCandidate)) }
func (h *searchCandidateHeap) Pop() any {
	old := *h
	value := old[len(old)-1]
	*h = old[:len(old)-1]
	return value
}

func searchCandidateBefore(a, b searchCandidate) bool {
	if a.relevance != b.relevance {
		return a.relevance > b.relevance
	}
	if a.score != b.score {
		return a.score < b.score
	}
	return a.id < b.id
}

// Each new search shuffles equally relevant candidates using a stable seed.
func searchShuffleScore(seed string, id int64) float64 {
	sum := sha256.Sum256([]byte(seed + ":" + str(id)))
	bits := binary.BigEndian.Uint64(sum[:8]) >> 11
	return (float64(bits) + 1) / (float64(1<<53) + 2)
}

func addSearchCandidate(h *searchCandidateHeap, limit int, candidate searchCandidate) {
	if len(*h) < limit {
		heap.Push(h, candidate)
	} else if searchCandidateBefore(candidate, (*h)[0]) {
		(*h)[0] = candidate
		heap.Fix(h, 0)
	}
}

func orderedSearchIDs(h searchCandidateHeap) []int64 {
	sort.Slice(h, func(i, j int) bool { return searchCandidateBefore(h[i], h[j]) })
	ids := make([]int64, len(h))
	for i := range h {
		ids[i] = h[i].id
	}
	return ids
}

func searchQueryHash(input Row, size int64) string {
	// Do not hash the computed "days" date cutoff; it must stay valid as time
	// advances while the browser is paging through a saved result.
	days := integer(input["days"])
	if days != 3 && days != 7 && days != 30 {
		days = 0
	}
	identity := Row{"q": strings.TrimSpace(str(input["q"])), "type": str(input["type"]), "category_id": integer(input["category_id"]), "featured": boolean(input["featured"]), "days": days, "page_size": size}
	if str(input["_bot_scope"]) == botTelegramSearchScope {
		identity["scope"] = botTelegramSearchScope
	}
	return hash(encode(identity))
}

func snapshotIDs(snapshot Row) ([]int64, error) {
	ids := []int64{}
	if err := json.Unmarshal([]byte(str(snapshot["candidate_ids"])), &ids); err != nil || len(ids) > searchWindowLimit {
		return nil, catalogErr(410, "搜索结果已失效，请重新搜索。")
	}
	return ids, nil
}

func (a *App) readSearchSnapshot(token, queryHash string) (Row, error) {
	if len(token) != 48 || strings.Trim(token, "0123456789abcdef") != "" {
		return nil, catalogErr(410, "搜索结果已失效，请重新搜索。")
	}
	snapshot, err := one(a.DB, "SELECT * FROM ts_search_snapshots WHERE token_hash=?", hash(token))
	if err != nil {
		return nil, err
	}
	if snapshot == nil || expired(snapshot["expires_at"]) {
		return nil, catalogErr(410, "搜索结果已过期，请重新搜索。")
	}
	if queryHash != "" && str(snapshot["query_hash"]) != queryHash {
		return nil, catalogErr(409, "搜索条件已改变，请发起新的搜索。")
	}
	return snapshot, nil
}

func (a *App) searchSnapshotCandidates(keyword, where string, args []any, useIndex bool) (*sql.Rows, bool, error) {
	if keyword == "" {
		rows, err := a.DB.Query("SELECT r.id,0 FROM ts_resources r WHERE "+where, args...)
		return rows, false, err
	}
	like := catalogLike(keyword)
	const phraseScore = `CASE WHEN r.title=? THEN 3000
		WHEN r.title LIKE ? ESCAPE '!' THEN 2000
		WHEN r.tags LIKE ? ESCAPE '!' THEN 1000
		WHEN r.description LIKE ? ESCAPE '!' THEN 100 ELSE 0 END`
	const phraseMatch = `(r.title LIKE ? ESCAPE '!' OR r.tags LIKE ? ESCAPE '!' OR r.description LIKE ? ESCAPE '!')`
	phraseArgs := []any{keyword, like, like, like}
	matchArgs := []any{like, like, like}
	groups := catalogQuerySearchGroups(keyword)
	if useIndex && len(groups) > 0 {
		// A concept matches one of its terms. Every concept must match, and
		// multiple aliases for a concept only contribute its best weight.
		terms := make([]string, 0, len(groups))
		indexArgs := append([]any{}, phraseArgs...)
		for i, group := range groups {
			for _, term := range group {
				terms = append(terms, "SELECT CAST(? AS BINARY) AS term, ? AS concept")
				indexArgs = append(indexArgs, term, i)
			}
		}
		indexArgs = append(indexArgs, len(groups))
		indexArgs = append(indexArgs, args...)
		indexArgs = append(indexArgs, phraseArgs...)
		indexArgs = append(indexArgs, args...)
		indexArgs = append(indexArgs, matchArgs...)
		rows, err := a.DB.Query(`SELECT r.id, (`+phraseScore+`)+hits.weight
			FROM (
				SELECT concepts.resource_id, SUM(concepts.weight) AS weight
				FROM (
					SELECT t.resource_id, q.concept, MAX(t.weight) AS weight
					FROM (`+strings.Join(terms, " UNION ALL ")+`) q
					JOIN ts_resource_search_terms t ON t.term=q.term
					GROUP BY t.resource_id, q.concept
				) concepts
				GROUP BY concepts.resource_id HAVING COUNT(*)=?
			) hits JOIN ts_resources r ON r.id=hits.resource_id
			WHERE `+where+`
			UNION ALL
			SELECT r.id, `+phraseScore+`
			FROM ts_resource_search_state s JOIN ts_resources r ON r.id>s.last_resource_id
			WHERE s.id=1 AND `+where+` AND `+phraseMatch+`
			  AND NOT EXISTS (
				SELECT 1 FROM ts_resource_search_terms t WHERE t.term=X'' AND t.resource_id=r.id
			  )`, indexArgs...)
		if !resourceSearchIndexMissing(err) {
			return rows, true, err
		}
	}
	// The literal path covers inputs outside the bounded index and preserves
	// search while an existing installation is waiting for the migration.
	literalArgs := append(phraseArgs, args...)
	literalArgs = append(literalArgs, matchArgs...)
	rows, err := a.DB.Query("SELECT r.id, "+phraseScore+" FROM ts_resources r WHERE "+where+" AND "+phraseMatch, literalArgs...)
	return rows, false, err
}

func (a *App) newSearchSnapshot(input Row, where string, args []any, size int64) (Row, string, error) {
	limit := int(size * 100)
	if limit > searchWindowLimit {
		limit = searchWindowLimit
	}
	token := randomHex(24)
	keyword := strings.TrimSpace(str(input["q"]))
	candidates := searchCandidateHeap{}
	total := int64(0)
	for useIndex := true; ; useIndex = false {
		rows, indexed, err := a.searchSnapshotCandidates(keyword, where, args, useIndex)
		if err != nil {
			return nil, "", err
		}
		// Keep the best matching IDs in a bounded heap and count all matches.
		for rows.Next() {
			var id int64
			var relevance int
			if err = rows.Scan(&id, &relevance); err != nil {
				break
			}
			total++
			addSearchCandidate(&candidates, limit, searchCandidate{id: id, relevance: relevance, score: searchShuffleScore(token, id)})
		}
		if err == nil {
			err = rows.Err()
		}
		// Release the connection before a fallback or the snapshot INSERT.
		_ = rows.Close()
		if err != nil {
			return nil, "", err
		}
		// A zero-hit index query can miss an infix or a match past the
		// indexed description budget. In that case use the original phrase.
		if total > 0 || !indexed {
			break
		}
	}
	ids := orderedSearchIDs(candidates)
	snapshot := Row{"query_hash": searchQueryHash(input, size), "candidate_ids": encode(ids), "total": total, "window_total": len(ids), "page_size": size, "created_at": now(), "expires_at": future(2 * time.Hour)}
	_, err := a.DB.Exec("INSERT INTO ts_search_snapshots(token_hash,query_hash,candidate_ids,total,window_total,page_size,created_at,expires_at) VALUES(?,?,?,?,?,?,?,?)", hash(token), snapshot["query_hash"], snapshot["candidate_ids"], total, len(ids), size, snapshot["created_at"], snapshot["expires_at"])
	return snapshot, token, err
}

func searchPageIDs(snapshot Row, page, size int64) ([]int64, error) {
	ids, err := snapshotIDs(snapshot)
	if err != nil {
		return nil, err
	}
	start := (page - 1) * size
	if start < 0 || start >= int64(len(ids)) {
		return []int64{}, nil
	}
	end := start + size
	if end > int64(len(ids)) {
		end = int64(len(ids))
	}
	return ids[start:end], nil
}

func (a *App) searchSnapshotPage(snapshot Row, page, size int64) ([]Row, error) {
	ids, err := searchPageIDs(snapshot, page, size)
	if err != nil || len(ids) == 0 {
		return []Row{}, err
	}
	marks, args := []string{}, []any{}
	for _, id := range ids {
		marks = append(marks, "?")
		args = append(args, id)
	}
	rows, err := query(a.DB, "SELECT r.*,c.name AS category_name FROM ts_resources r LEFT JOIN ts_categories c ON c.id=r.category_id WHERE r.status='published' AND r.id IN ("+strings.Join(marks, ",")+")", args...)
	if err != nil {
		return nil, err
	}
	byID := map[int64]Row{}
	for _, row := range rows {
		delete(row, "like_count")
		byID[integer(row["id"])] = row
	}
	result := []Row{}
	for slot, id := range ids {
		if row := byID[id]; row != nil {
			row["snapshot_position"] = (page-1)*size + int64(slot) + 1
			result = append(result, row)
		}
	}
	return result, nil
}

func (a *App) snapshotSearch(input Row, where string, args []any, page, size int64) (Row, error) {
	token := str(input["search_token"])
	var snapshot Row
	var err error
	if token == "" {
		snapshot, token, err = a.newSearchSnapshot(input, where, args, size)
	} else {
		snapshot, err = a.readSearchSnapshot(token, searchQueryHash(input, size))
	}
	if err != nil {
		return nil, err
	}
	rows, err := a.searchSnapshotPage(snapshot, page, size)
	window := integer(snapshot["window_total"])
	return Row{"items": rows, "total": snapshot["total"], "window_total": window, "page": page, "page_size": size, "total_pages": (window + size - 1) / size, "has_more": page*size < window, "search_token": token, "snapshot_at": snapshot["created_at"], "expires_at": snapshot["expires_at"]}, err
}

// PurgeSearchSnapshots only removes expired short-lived search state.
func (a *App) PurgeSearchSnapshots() (int64, error) {
	res, err := a.DB.Exec("DELETE FROM ts_search_snapshots WHERE expires_at<=? LIMIT 2000", now())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
