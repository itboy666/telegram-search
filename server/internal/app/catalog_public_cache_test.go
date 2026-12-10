package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCatalogPublicCacheRoutesMySQL(t *testing.T) {
	a := newCatalogKeywordSearchFixture(t)
	a.Mux = http.NewServeMux()
	a.RegisterCatalog()
	read := func(path string) any {
		t.Helper()
		w := httptest.NewRecorder()
		a.Mux.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 {
			t.Fatalf("public route %s returned %d: %s", path, w.Code, w.Body.String())
		}
		return decode(w.Body.String())["data"]
	}
	if count := integer(object(read("/api/public/config"))["resource_count"]); count != 0 {
		t.Fatalf("empty catalog count = %d", count)
	}
	if rows := array(read("/api/public/categories")); len(rows) != 0 {
		t.Fatal("empty categories were not returned as a JSON list")
	}
	category, err := a.catalogSaveCategory(Row{"name": "公开缓存分类"}, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	id := seedCatalogKeywordResource(t, a, Row{"title": "公开缓存资源", "category_id": category["id"]}, true)
	if count := integer(object(read("/api/public/config"))["resource_count"]); count != 1 {
		t.Fatalf("committed resource did not refresh public count: %d", count)
	}
	if rows := array(read("/api/public/categories")); len(rows) != 1 || str(object(rows[0])["name"]) != "公开缓存分类" {
		t.Fatalf("category creation did not refresh public list: %v", rows)
	}
	if _, err := a.catalogSaveCategory(Row{"name": "分类更新"}, integer(category["id"]), 0); err != nil {
		t.Fatal(err)
	}
	if rows := array(read("/api/public/categories")); len(rows) != 1 || str(object(rows[0])["name"]) != "分类更新" {
		t.Fatalf("category rename did not refresh public list: %v", rows)
	}
	if _, err := a.catalogSaveResource(Row{"status": "hidden"}, id, 0); err != nil {
		t.Fatal(err)
	}
	if count := integer(object(read("/api/public/config"))["resource_count"]); count != 0 {
		t.Fatalf("hidden resource remained in public count: %d", count)
	}
	// Operational metrics must obey the dashboard's field permissions.
	for _, allowed := range []bool{false, true} {
		access := &Access{Fields: map[string]FieldAccess{"dashboard": {}}}
		if allowed {
			access.Fields["dashboard"] = FieldAccess{Read: []string{"search_cache"}}
		}
		dashboard, err := a.catalogDashboard(access)
		if err != nil {
			t.Fatal(err)
		}
		_, present := dashboard["search_cache"]
		if present != allowed {
			t.Fatalf("cache metrics field permission allowed=%t present=%t", allowed, present)
		}
	}
}
