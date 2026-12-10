package app

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func seedCatalogCacheCleanup(t *testing.T, a *App, count int, expires string) {
	t.Helper()
	for base := 0; base < count; base += 1000 {
		last := min(base+1000, count)
		groups := make([]string, 0, last-base)
		args := make([]any, 0, (last-base)*2)
		for i := base; i < last; i++ {
			groups = append(groups, "(?,1,'{}',?)")
			args = append(args, hash("cleanup-fixture:"+str(i)), expires)
		}
		if _, err := a.DB.Exec("INSERT INTO ts_catalog_cache(cache_key,version,payload,expires_at) VALUES "+strings.Join(groups, ","), args...); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCatalogCacheCleanupMySQL(t *testing.T) {
	a := newCatalogKeywordSearchFixture(t)
	seedCatalogCacheCleanup(t, a, 6001, future(-time.Minute))
	liveKey := hash("live-cleanup-fixture")
	if _, err := a.DB.Exec("INSERT INTO ts_catalog_cache(cache_key,version,payload,expires_at) VALUES(?,7,'{\"live\":true}',?)", liveKey, future(time.Hour)); err != nil {
		t.Fatal(err)
	}
	deleted, err := a.PurgeCatalogCache(context.Background())
	if err != nil || deleted != 6001 {
		t.Fatal("cleanup did not drain multiple bounded batches", deleted, err)
	}
	row, err := one(a.DB, "SELECT version,payload FROM ts_catalog_cache WHERE cache_key=?", liveKey)
	if err != nil || integer(row["version"]) != 7 || str(row["payload"]) != `{"live":true}` {
		t.Fatal("cleanup changed a live shared cache entry", row, err)
	}
	if deleted, err = a.PurgeCatalogCache(context.Background()); err != nil || deleted != 0 {
		t.Fatal("empty cleanup should succeed without mutations", deleted, err)
	}
	seedCatalogCacheCleanup(t, a, 1, future(-time.Minute))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if deleted, err = a.PurgeCatalogCache(ctx); !errors.Is(err, context.Canceled) || deleted != 0 {
		t.Fatal("caller cancellation must propagate without deleting", deleted, err)
	}
}

func TestCatalogCacheCleanupBudgetMySQL(t *testing.T) {
	a := newCatalogKeywordSearchFixture(t)
	seedCatalogCacheCleanup(t, a, 1, future(-time.Minute))
	key := hash("cleanup-fixture:0")
	liveKey := hash("budget-live-fixture")
	if _, err := a.DB.Exec("INSERT INTO ts_catalog_cache(cache_key,version,payload,expires_at) VALUES(?,1,'{}',?)", liveKey, future(time.Hour)); err != nil {
		t.Fatal(err)
	}
	lock, err := a.DB.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	if _, err = lock.Exec("UPDATE ts_catalog_cache SET payload='{\"locked\":true}' WHERE cache_key=?", key); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	deleted, err := a.PurgeCatalogCache(context.Background())
	elapsed := time.Since(started)
	if err != nil || deleted != 0 {
		t.Fatal("own cleanup budget must stop without failing subsequent work", deleted, err)
	}
	if elapsed < catalogCacheCleanupBudget/2 || elapsed > 3*time.Second {
		t.Fatal("blocked cleanup did not respect its time budget", elapsed)
	}
	if err = lock.Rollback(); err != nil {
		t.Fatal(err)
	}
	// A server can finish the cancelled autocommit DELETE after its row lock
	// is released. Both that completion and a subsequent retry are safe.
	if deleted, err = a.PurgeCatalogCache(context.Background()); err != nil || deleted < 0 || deleted > 1 {
		t.Fatal("cleanup retry after budget exhaustion failed", deleted, err)
	}
	if n, err := cCount(a.DB, "SELECT COUNT(*) FROM ts_catalog_cache WHERE cache_key=?", key); err != nil || n != 0 {
		t.Fatal("expired entry remained after cleanup retry", n, err)
	}
	if n, err := cCount(a.DB, "SELECT COUNT(*) FROM ts_catalog_cache WHERE cache_key=?", liveKey); err != nil || n != 1 {
		t.Fatal("budget exhaustion changed an unexpired entry", n, err)
	}
}

func TestCatalogSnapshotCleanupMySQL(t *testing.T) {
	a := newCatalogKeywordSearchFixture(t)
	resource := seedCatalogKeywordResource(t, a, Row{"title": "清理应保留此资源"}, true)
	for base := 0; base < 2501; base += 500 {
		groups, args := []string{}, []any{}
		for i := base; i < min(base+500, 2501); i++ {
			groups = append(groups, "(?,?,'[]',0,0,12,?,?)")
			args = append(args, hash("snapshot-cleanup:"+str(i)), hash("fixture"), now(), future(-time.Minute))
		}
		if _, err := a.DB.Exec(`INSERT INTO ts_search_snapshots
			(token_hash,query_hash,candidate_ids,total,window_total,page_size,created_at,expires_at)
			VALUES `+strings.Join(groups, ","), args...); err != nil {
			t.Fatal(err)
		}
	}
	live := hash("snapshot-cleanup:live")
	if _, err := a.DB.Exec(`INSERT INTO ts_search_snapshots
		(token_hash,query_hash,candidate_ids,total,window_total,page_size,created_at,expires_at)
		VALUES(?,?,'[]',0,0,12,?,?)`, live, hash("fixture"), now(), future(time.Hour)); err != nil {
		t.Fatal(err)
	}
	seedCatalogCacheCleanup(t, a, 1, future(-time.Minute))
	if deleted, err := a.PurgeSearchSnapshots(); err != nil || deleted != 2501 {
		t.Fatalf("snapshot cleanup did not drain multiple batches: %d %v", deleted, err)
	}
	if count, err := cCount(a.DB, "SELECT COUNT(*) FROM ts_search_snapshots WHERE token_hash=?", live); err != nil || count != 1 {
		t.Fatal("live search snapshot was removed", count, err)
	}
	if count, err := cCount(a.DB, "SELECT COUNT(*) FROM ts_catalog_cache"); err != nil || count != 0 {
		t.Fatal("expired shared cache was not reclaimed", count, err)
	}
	if count, err := cCount(a.DB, "SELECT COUNT(*) FROM ts_resources WHERE id=?", resource); err != nil || count != 1 {
		t.Fatal("ephemeral cleanup changed a catalog resource", count, err)
	}
}
