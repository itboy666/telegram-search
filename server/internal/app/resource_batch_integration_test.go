package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestResourceBatchMySQL(t *testing.T) {
	d := installerDatabaseFixture(t)
	ctx := context.Background()
	conn, err := installDB(ctx, d, false)
	if err != nil {
		t.Fatal(err)
	}
	_, err = conn.ExecContext(ctx, "CREATE DATABASE `"+d.Name+"`")
	conn.Close()
	if err != nil {
		t.Fatal(err)
	}
	db, err := installDB(ctx, d, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	a := appWithDatabase(installerRoot(t), d.env(), db)
	if err = a.migrate(ctx, false); err != nil {
		t.Fatal(err)
	}
	a.Register()

	insert := func(table string, row Row) int64 {
		t.Helper()
		id, err := catalogInsert(db, table, row)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	type session struct {
		id          int64
		token, csrf string
	}
	admin := func(name string, permissions []any, fields Row) session {
		t.Helper()
		id := insert("admins", Row{
			"username": name, "display_name": name, "password_hash": "",
			"status": 1, "created_at": now(),
		})
		role, err := a.catalogSaveRole(Row{"name": name, "permissions": permissions, "fields": Row{"resources": fields}}, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec("INSERT INTO ts_admin_roles(admin_id,role_id) VALUES (?,?)", id, role["id"]); err != nil {
			t.Fatal(err)
		}
		s := session{id, randomHex(32), randomHex(24)}
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err = insertSession(tx, "admin", id, s.token, s.csrf); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}
		return s
	}
	deleter := admin("delete_resources", []any{"resources.read", "resources.delete"}, Row{})
	archiver := admin("archive_resources", []any{"resources.read", "resources.archive"}, Row{"status": "write"})
	readOnly := admin("archive_resources_without_field", []any{"resources.read", "resources.archive"}, Row{"status": "read"})

	url := func(name string) string { return "https://t.me/resource_batch_" + name }
	resource := func(name, status string) int64 {
		return insert("resources", Row{
			"title": "Resource " + name, "url": url(name), "url_hash": hash(url(name)), "status": status,
			"type": "channel", "description": "", "created_at": now(), "updated_at": now(),
		})
	}
	first := resource("first", "published")
	second := resource("second", "published")
	blocked := resource("blocked", "blocked")
	invalid := resource("invalid", "invalid")
	linked := resource("linked", "published")
	user := insert("users", Row{"username": "resource_batch", "display_name": "Fixture", "password_hash": "", "status": 1, "created_at": now()})
	insert("favorites", Row{"user_id": user, "resource_id": first, "created_at": now()})
	insert("submissions", Row{
		"title": "Reviewed fixture", "url": url("linked"), "url_hash": hash(url("linked")), "status": "approved",
		"resource_id": linked, "user_id": user, "type": "channel", "description": "", "created_at": now(),
	})

	handler := a.Handler()
	call := func(s session, action string, ids any, status int) Row {
		t.Helper()
		data, err := json.Marshal(Row{"ids": ids, "action": action})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "https://example.com/admin/api/resources/batch", bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", s.csrf)
		if s.token != "" {
			req.AddCookie(&http.Cookie{Name: "starindex_admin", Value: s.token})
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("%s %v returned %d, want %d: %s", action, ids, rec.Code, status, rec.Body)
		}
		var reply Row
		if err := json.Unmarshal(rec.Body.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
		return reply
	}
	count := func(stmt string, args ...any) int64 {
		t.Helper()
		n, err := cCount(db, stmt, args...)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	firstTwo := []int64{second, first}
	call(session{}, "delete", firstTwo, http.StatusUnauthorized)
	call(session{deleter.id, deleter.token, ""}, "delete", firstTwo, http.StatusForbidden)
	call(readOnly, "archive", firstTwo, http.StatusForbidden)
	call(deleter, "archive", firstTwo, http.StatusForbidden)
	call(archiver, "delete", firstTwo, http.StatusForbidden)
	for _, ids := range []any{[]int64{}, []int64{first, first}, []any{0, 2.5}, []any{"1"}, make([]int64, 51)} {
		call(deleter, "delete", ids, http.StatusUnprocessableEntity)
	}
	for _, protected := range []int64{blocked, invalid, linked} {
		reply := call(deleter, "delete", []int64{protected, first}, http.StatusConflict)
		if !strings.Contains(str(reply["message"]), "#"+str(protected)) {
			t.Fatalf("response did not identify the protected resource: %v", reply)
		}
	}
	for _, protected := range []int64{blocked, invalid} {
		reply := call(archiver, "archive", []int64{protected, first}, http.StatusConflict)
		if !strings.Contains(str(reply["message"]), "#"+str(protected)) {
			t.Fatalf("archive response did not identify the protected resource: %v", reply)
		}
	}
	call(archiver, "archive", []int64{first, 99999}, http.StatusNotFound)
	if count("SELECT COUNT(*) FROM ts_resources WHERE id IN (?,?) AND status='published'", first, second) != 2 ||
		count("SELECT COUNT(*) FROM ts_resources WHERE id IN (?,?) AND status IN ('blocked','invalid')", blocked, invalid) != 2 ||
		count("SELECT COUNT(*) FROM ts_favorites WHERE resource_id=?", first) != 1 ||
		count("SELECT COUNT(*) FROM ts_audit_logs WHERE actor_id IN (?,?)", deleter.id, archiver.id) != 0 {
		t.Fatal("failed batch changed resources, favorites or audit records")
	}

	archived := call(archiver, "archive", []int64{linked, first}, http.StatusOK)
	if integer(object(archived["data"])["count"]) != 2 ||
		count("SELECT COUNT(*) FROM ts_resources WHERE id IN (?,?) AND status='archived'", first, linked) != 2 ||
		count("SELECT COUNT(*) FROM ts_submissions WHERE resource_id=?", linked) != 1 ||
		count("SELECT COUNT(*) FROM ts_audit_logs WHERE actor_id=? AND action='归档资源'", archiver.id) != 2 {
		t.Fatal("batch archive did not retain review history or audit both changes")
	}
	deleted := call(deleter, "delete", firstTwo, http.StatusOK)
	if integer(object(deleted["data"])["count"]) != 2 ||
		count("SELECT COUNT(*) FROM ts_resources WHERE id IN (?,?)", first, second) != 0 ||
		count("SELECT COUNT(*) FROM ts_favorites WHERE resource_id=?", first) != 0 ||
		count("SELECT COUNT(*) FROM ts_audit_logs WHERE actor_id=? AND action='删除记录'", deleter.id) != 2 {
		t.Fatal("batch delete did not remove both resources, clean up favorites or audit both changes")
	}
}
