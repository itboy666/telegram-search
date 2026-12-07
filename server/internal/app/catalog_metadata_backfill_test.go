package app

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"
)

func catalogMetadataBackfillTerms(t *testing.T, app *App, id int64) map[string]int {
	t.Helper()
	rows, err := app.DB.Query("SELECT term,weight FROM ts_resource_search_terms WHERE resource_id=?", id)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	terms := make(map[string]int)
	for rows.Next() {
		var term string
		var weight int
		if err := rows.Scan(&term, &weight); err != nil {
			t.Fatal(err)
		}
		terms[term] = weight
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return terms
}

func assertCatalogMetadataBackfillTerms(t *testing.T, app *App, id int64) {
	t.Helper()
	resource, err := one(app.DB, "SELECT * FROM ts_resources WHERE id=?", id)
	if err != nil {
		t.Fatal(err)
	}
	want := catalogResourceSearchTerms(resource)
	want[""] = 0
	if got := catalogMetadataBackfillTerms(t, app, id); !reflect.DeepEqual(got, want) {
		t.Fatalf("resource %d terms = %#v, want %#v", id, got, want)
	}
}

func TestCatalogMetadataBackfillPreservesSourceAndReindexesMySQL(t *testing.T) {
	app := newCatalogKeywordSearchFixture(t)
	category, err := app.DB.Exec("INSERT INTO ts_categories(name,created_at) VALUES(?,?)", "历史分类", now())
	if err != nil {
		t.Fatal(err)
	}
	categoryID, err := category.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	title := "星图研习社 " + strings.Repeat("完整标题", 30)
	description := strings.Repeat("原始介绍不应被修改。", 80) + "\n#星际观测 #天文仪器"
	group := seedCatalogKeywordResource(t, app, Row{
		"title": title, "description": description, "tags": "人工标签,优先保留", "type": "group",
		"status": "hidden", "category_id": categoryID, "members": 12345, "source": "manual",
		"featured": 1, "created_at": "2025-01-02 03:04:05", "updated_at": "2025-02-03 04:05:06",
	}, true)
	channel := seedCatalogKeywordResource(t, app, Row{
		"title": "公开观测站", "description": description, "tags": "手工维护",
	}, true)
	website := seedCatalogKeywordResource(t, app, Row{
		"title": "非 Telegram 网站", "description": "#网站不自动补标签",
		"type": "website", "url": "https://example.com/metadata-fixture", "tags": "网站手工标签",
	}, true)
	otherURL := seedCatalogKeywordResource(t, app, Row{
		"title": "其他站点", "description": "#非Telegram地址", "type": "other",
		"url": "https://example.net/metadata-fixture", "tags": "手工标签",
	}, false)
	before, err := one(app.DB, "SELECT * FROM ts_resources WHERE id=?", group)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate completed indexes created by the old keyword rules.
	for _, id := range []int64{group, channel, website} {
		if _, err := app.DB.Exec("DELETE FROM ts_resource_search_terms WHERE resource_id=?", id); err != nil {
			t.Fatal(err)
		}
		if _, err := app.DB.Exec("INSERT INTO ts_resource_search_terms(term,resource_id,weight) VALUES(X'',?,0),('obsolete_fixture_term',?,1)", id, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := app.DB.Exec("UPDATE ts_resource_search_state SET last_resource_id=? WHERE id=1", otherURL); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if scanned, err := app.backfillResourceMetadataBatch(ctx); err != nil || scanned != 4 {
		t.Fatalf("metadata backfill scanned %d rows, error = %v", scanned, err)
	}
	after, err := one(app.DB, "SELECT * FROM ts_resources WHERE id=?", group)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := str(after["tags"]), catalogMetadataTags(title, description, str(before["tags"])); got != want ||
		!strings.Contains(got, "人工标签") || !strings.Contains(got, "星际观测") {
		t.Fatalf("merged resource tags = %q, want %q with manual and extracted tags", got, want)
	}
	delete(before, "tags")
	delete(after, "tags")
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("metadata backfill changed source fields: after=%#v, before=%#v", after, before)
	}
	for _, id := range []int64{group, channel, website, otherURL} {
		assertCatalogMetadataBackfillTerms(t, app, id)
	}
	for id, want := range map[int64]string{website: "网站手工标签", otherURL: "手工标签"} {
		row, err := one(app.DB, "SELECT tags FROM ts_resources WHERE id=?", id)
		if err != nil || str(row["tags"]) != want {
			t.Fatalf("non-Telegram resource %d tags changed: %#v, %v", id, row, err)
		}
	}
	if scanned, err := app.backfillResourceMetadataBatch(ctx); err != nil || scanned != 0 {
		t.Fatalf("completed metadata backfill scanned %d rows, error = %v", scanned, err)
	}
	state, err := one(app.DB, "SELECT last_resource_id FROM ts_resource_search_state WHERE id=1")
	if err != nil || integer(state["last_resource_id"]) != otherURL {
		t.Fatalf("metadata backfill changed original index checkpoint: %#v, %v", state, err)
	}
	assertCatalogKeywordResultIDs(t, searchCatalogKeywords(t, app, Row{"q": "星际观测"}), channel)
}

func TestCatalogMetadataBackfillRollsBackAtomicallyMySQL(t *testing.T) {
	app := newCatalogKeywordSearchFixture(t)
	id := seedCatalogKeywordResource(t, app, Row{
		"title": "原子回填", "description": "#事务测试", "tags": "原有标签",
	}, true)
	original := catalogMetadataBackfillTerms(t, app, id)
	if _, err := app.DB.Exec(`CREATE TRIGGER reject_metadata_checkpoint
		BEFORE UPDATE ON ts_resource_search_state FOR EACH ROW
		BEGIN
			IF NEW.id=2 THEN
				SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='fixture checkpoint failure';
			END IF;
		END`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if scanned, err := app.backfillResourceMetadataBatch(ctx); err == nil || scanned != 0 {
		t.Fatalf("failed checkpoint must roll back, scanned=%d, error=%v", scanned, err)
	}
	row, err := one(app.DB, "SELECT tags FROM ts_resources WHERE id=?", id)
	if err != nil || str(row["tags"]) != "原有标签" {
		t.Fatalf("failed backfill retained tag changes: %#v, %v", row, err)
	}
	if got := catalogMetadataBackfillTerms(t, app, id); !reflect.DeepEqual(got, original) {
		t.Fatalf("failed backfill changed terms: %#v, want %#v", got, original)
	}
	state, err := one(app.DB, "SELECT last_resource_id FROM ts_resource_search_state WHERE id=2")
	if err != nil || integer(state["last_resource_id"]) != 0 {
		t.Fatalf("failed backfill advanced checkpoint: %#v, %v", state, err)
	}
	if _, err := app.DB.Exec("DROP TRIGGER reject_metadata_checkpoint"); err != nil {
		t.Fatal(err)
	}
	if scanned, err := app.backfillResourceMetadataBatch(ctx); err != nil || scanned != 1 {
		t.Fatalf("retry scanned=%d, error=%v", scanned, err)
	}
	assertCatalogMetadataBackfillTerms(t, app, id)
}

func TestCatalogMetadataBackfillBoundedAndResumableMySQL(t *testing.T) {
	app := newCatalogKeywordSearchFixture(t)
	var lastID int64
	for i := 0; i <= resourceSearchBackfillBatchSize; i++ {
		lastID = seedCatalogKeywordResource(t, app, Row{"title": "分批回填", "description": "#断点续跑"}, false)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if scanned, err := app.backfillResourceMetadataBatch(ctx); err != nil || scanned != resourceSearchBackfillBatchSize {
		t.Fatalf("first batch scanned=%d, error=%v", scanned, err)
	}
	row, err := one(app.DB, "SELECT tags FROM ts_resources WHERE id=?", lastID)
	if err != nil || str(row["tags"]) != "" {
		t.Fatalf("first batch touched resource beyond its limit: %#v, %v", row, err)
	}
	// A fresh worker instance resumes the same persistent checkpoint.
	restarted := &App{DB: app.DB}
	if scanned, err := restarted.backfillResourceMetadataBatch(ctx); err != nil || scanned != 1 {
		t.Fatalf("resumed batch scanned=%d, error=%v", scanned, err)
	}
	assertCatalogMetadataBackfillTerms(t, app, lastID)
	if scanned, err := restarted.backfillResourceMetadataBatch(ctx); err != nil || scanned != 0 {
		t.Fatalf("completed backfill scanned=%d, error=%v", scanned, err)
	}
}

func TestCatalogMetadataBackfillBeforeMigrationMySQL(t *testing.T) {
	app := newCatalogKeywordSearchFixture(t)
	id := seedCatalogKeywordResource(t, app, Row{"title": "旧版索引继续工作", "description": "#暂不更新"}, false)
	if _, err := app.DB.Exec("DELETE FROM ts_resource_search_state WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if scanned, err := app.backfillResourceMetadataBatch(ctx); err != nil || scanned != 0 {
		t.Fatalf("unmigrated metadata backfill scanned=%d, error=%v", scanned, err)
	}
	if scanned, err := app.backfillResourceSearchBatch(ctx); err != nil || scanned != 1 {
		t.Fatalf("original index backfill scanned=%d, error=%v", scanned, err)
	}
	assertCatalogMetadataBackfillTerms(t, app, id)
	row, err := one(app.DB, "SELECT tags FROM ts_resources WHERE id=?", id)
	if err != nil || str(row["tags"]) != "" {
		t.Fatalf("unmigrated metadata backfill touched resource: %#v, %v", row, err)
	}
}

func TestCatalogMetadataBackfillMigrationPreservesCheckpointsMySQL(t *testing.T) {
	app := newCatalogKeywordSearchFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err := app.DB.Exec("DELETE FROM ts_resource_search_state WHERE id=2"); err != nil {
		t.Fatal(err)
	}
	if _, err := app.DB.Exec("DELETE FROM ts_schema_migrations WHERE version=?", resourceMetadataTagsMigration); err != nil {
		t.Fatal(err)
	}
	if _, err := app.DB.Exec("UPDATE ts_resource_search_state SET last_resource_id=91 WHERE id=1"); err != nil {
		t.Fatal(err)
	}
	status, err := readDatabaseUpgradeStatus(ctx, app.DB)
	if err != nil || status.UpToDate || len(status.PendingVersions) != 1 || status.PendingVersions[0] != resourceMetadataTagsMigration {
		t.Fatalf("metadata migration not pending: %+v, %v", status, err)
	}

	for attempt := range 2 {
		if err := app.migrate(ctx, false); err != nil {
			t.Fatal(err)
		}
		var metadataCursor, indexCursor int64
		if err := app.DB.QueryRowContext(ctx, "SELECT last_resource_id FROM ts_resource_search_state WHERE id=2").Scan(&metadataCursor); err != nil {
			t.Fatal(err)
		}
		if err := app.DB.QueryRowContext(ctx, "SELECT last_resource_id FROM ts_resource_search_state WHERE id=1").Scan(&indexCursor); err != nil {
			t.Fatal(err)
		}
		wantMetadataCursor := int64(0)
		if attempt == 1 {
			wantMetadataCursor = 37
		}
		if metadataCursor != wantMetadataCursor || indexCursor != 91 {
			t.Fatalf("migration %d checkpoints: metadata=%d, index=%d; want metadata=%d, index=91", attempt, metadataCursor, indexCursor, wantMetadataCursor)
		}
		status, err = readDatabaseUpgradeStatus(ctx, app.DB)
		if err != nil || !status.UpToDate || len(status.PendingVersions) != 0 ||
			status.CurrentVersion != migrationVersions[len(migrationVersions)-1] {
			t.Fatalf("metadata migration %d did not finish: %+v, %v", attempt, status, err)
		}
		if attempt == 0 {
			if _, err := app.DB.Exec("UPDATE ts_resource_search_state SET last_resource_id=37 WHERE id=2"); err != nil {
				t.Fatal(err)
			}
		}
	}
}
