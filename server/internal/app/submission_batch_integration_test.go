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

func TestSubmissionBatchMySQL(t *testing.T) {
	d := installerDatabaseFixture(t)
	ctx := context.Background()
	connection, err := installDB(ctx, d, false)
	if err != nil {
		t.Fatal(err)
	}
	_, err = connection.ExecContext(ctx, "CREATE DATABASE `"+d.Name+"`")
	connection.Close()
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
	handler := a.Handler()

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
	adminSession := func(name string, permissions []any, fields Row, super bool) session {
		t.Helper()
		id := insert("admins", Row{"username": name, "display_name": name, "password_hash": "", "status": 1, "is_super": super, "created_at": now()})
		if len(permissions) > 0 {
			role, err := a.catalogSaveRole(Row{"name": name, "permissions": append([]any{"submissions.read"}, permissions...), "fields": Row{"submissions": fields}}, id, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec("INSERT INTO ts_admin_roles(admin_id,role_id) VALUES(?,?)", id, role["id"]); err != nil {
				t.Fatal(err)
			}
		}
		token, csrf := randomHex(32), randomHex(24)
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err = insertSession(tx, "admin", id, token, csrf); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}
		return session{id, token, csrf}
	}
	super := adminSession("batch_super", nil, nil, true)
	reviewer := adminSession("batch_reviewer", []any{"submissions.review"}, Row{"status": "write", "review_note": "write"}, false)
	statusOnly := adminSession("batch_status_only", []any{"submissions.review"}, Row{"status": "write", "review_note": "read"}, false)
	readStatus := adminSession("batch_read_status", []any{"submissions.review"}, Row{"status": "read", "review_note": "write"}, false)
	deleter := adminSession("batch_deleter", []any{"submissions.delete"}, Row{}, false)
	user := insert("users", Row{"username": "batch_submitter", "display_name": "Batch fixture", "password_hash": "", "status": 1, "created_at": now()})
	url := func(name string) string { return "https://t.me/batch_" + name }
	pending := func(name string) int64 {
		t.Helper()
		return insert("submissions", Row{
			"title": "Batch fixture " + name, "url": url(name), "url_hash": hash(url(name)),
			"type": "channel", "description": "", "status": "pending", "user_id": user,
			"created_at": now(),
		})
	}
	call := func(s session, origin string, body Row, status int) Row {
		t.Helper()
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "https://example.com/admin/api/submissions/batch", bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", s.csrf)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if s.token != "" {
			req.AddCookie(&http.Cookie{Name: "starindex_admin", Value: s.token})
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("batch %v returned %d, want %d: %s", body, rec.Code, status, rec.Body)
		}
		var out Row
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return object(out["data"])
	}
	submission := func(id int64) Row {
		t.Helper()
		row, err := one(db, "SELECT * FROM ts_submissions WHERE id=?", id)
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	auditCount := func(actor int64) int64 {
		t.Helper()
		n, err := cCount(db, "SELECT COUNT(*) FROM ts_audit_logs WHERE actor_id=?", actor)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	approveIDs := []int64{pending("approve_one"), pending("approve_two")}

	t.Run("authorization and validation", func(t *testing.T) {
		ids := approveIDs
		approve := Row{"ids": ids, "action": "approve"}
		before := auditCount(super.id)
		call(session{}, "", approve, http.StatusUnauthorized)
		call(session{super.id, super.token, ""}, "", approve, http.StatusForbidden)
		call(super, "https://other.example", approve, http.StatusForbidden)
		call(deleter, "", approve, http.StatusForbidden)
		call(readStatus, "", approve, http.StatusForbidden)
		call(reviewer, "", Row{"ids": ids, "action": "delete"}, http.StatusForbidden)
		call(statusOnly, "", Row{"ids": ids, "action": "reject", "note": "有审核备注"}, http.StatusForbidden)
		for name, body := range map[string]Row{
			"empty":          {"ids": []int64{}, "action": "approve"},
			"duplicate":      {"ids": []int64{ids[0], ids[0]}, "action": "approve"},
			"string ID":      {"ids": []any{str(ids[0])}, "action": "approve"},
			"fractional ID":  {"ids": []any{1.5}, "action": "approve"},
			"zero ID":        {"ids": []int64{0}, "action": "approve"},
			"invalid action": {"ids": ids, "action": "archive"},
			"unexpected key": {"ids": ids, "action": "approve", "status": "approved"},
			"missing reason": {"ids": ids, "action": "reject"},
			"empty reason":   {"ids": ids, "action": "reject", "note": " \t "},
			"long reason":    {"ids": ids, "action": "reject", "note": strings.Repeat("拒", 501)},
		} {
			t.Run(name, func(t *testing.T) { call(super, "", body, http.StatusUnprocessableEntity) })
		}
		for _, id := range ids {
			if str(submission(id)["status"]) != "pending" {
				t.Fatal("invalid or unauthorized request changed a submission")
			}
		}
		if auditCount(super.id) != before {
			t.Fatal("invalid batch created success audit records")
		}
	})
	t.Run("approve and reject", func(t *testing.T) {
		rejectIDs := []int64{pending("reject_one"), pending("reject_two")}
		before := auditCount(reviewer.id)
		out := call(reviewer, "", Row{"ids": approveIDs, "action": "approve"}, http.StatusOK)
		if integer(out["count"]) != 2 {
			t.Fatal("approval did not report both submissions")
		}
		for _, id := range approveIDs {
			row := submission(id)
			resourceID := integer(row["resource_id"])
			resource, err := catalogRecord(db, "resources", resourceID, false)
			if err != nil || str(row["status"]) != "approved" || integer(row["reviewer_id"]) != reviewer.id ||
				row["reviewed_at"] == nil || str(resource["url"]) != str(row["url"]) ||
				str(resource["status"]) != "published" || integer(resource["owner_id"]) != user {
				t.Fatalf("approval did not publish or link the resource for submission %d: %v", id, err)
			}
		}
		out = call(reviewer, "", Row{"ids": rejectIDs, "action": "reject", "note": "  内容不符合要求  "}, http.StatusOK)
		if integer(out["count"]) != 2 {
			t.Fatal("rejection did not report both submissions")
		}
		for _, id := range rejectIDs {
			row := submission(id)
			if str(row["status"]) != "rejected" || str(row["review_note"]) != "内容不符合要求" ||
				integer(row["reviewer_id"]) != reviewer.id || row["reviewed_at"] == nil || row["resource_id"] != nil {
				t.Fatalf("rejection did not retain the reason and reviewer for submission %d", id)
			}
		}
		if auditCount(reviewer.id) != before+4 {
			t.Fatal("approval and rejection must audit each reviewed submission")
		}
	})
	t.Run("rollback", func(t *testing.T) {
		first := pending("rollback_one")
		conflict := pending("rollback_two")
		// Simulate an inconsistent legacy row whose URL has already been published.
		resourceID := insert("resources", Row{
			"title": "Existing fixture", "url": url("rollback_two"), "url_hash": hash(url("rollback_two")),
			"type": "channel", "status": "published", "description": "", "created_at": now(), "updated_at": now(),
		})
		before := auditCount(reviewer.id)
		call(reviewer, "", Row{"ids": []int64{first, conflict}, "action": "approve"}, http.StatusUnprocessableEntity)
		call(reviewer, "", Row{"ids": []int64{first, 999999}, "action": "reject", "note": "测试回滚"}, http.StatusNotFound)
		for _, id := range []int64{first, conflict} {
			row := submission(id)
			if str(row["status"]) != "pending" || row["resource_id"] != nil || row["reviewed_at"] != nil {
				t.Fatalf("failed batch partially processed submission %d", id)
			}
		}
		n, err := cCount(db, "SELECT COUNT(*) FROM ts_resources WHERE url_hash=?", hash(url("rollback_one")))
		if err != nil || n != 0 || auditCount(reviewer.id) != before {
			t.Fatal("failed approval left a published resource or audit record")
		}
		out := call(deleter, "", Row{"ids": []int64{first, conflict}, "action": "delete"}, http.StatusOK)
		if integer(out["count"]) != 2 || submission(first) != nil || submission(conflict) != nil {
			t.Fatal("deletion did not remove the pending submissions")
		}
		published, err := catalogRecord(db, "resources", resourceID, false)
		if err != nil || str(published["status"]) != "published" || str(published["url"]) != url("rollback_two") {
			t.Fatalf("deletion affected the already published resource: %v", err)
		}
	})
	t.Run("approved records cannot be deleted", func(t *testing.T) {
		approvedID := pending("already_approved")
		deleteIDs := []int64{pending("delete_one"), pending("delete_two")}
		call(reviewer, "", Row{"ids": []int64{approvedID}, "action": "approve"}, http.StatusOK)
		before := auditCount(deleter.id)
		call(deleter, "", Row{"ids": []int64{deleteIDs[0], approvedID}, "action": "delete"}, http.StatusConflict)
		if str(submission(deleteIDs[0])["status"]) != "pending" ||
			str(submission(approvedID)["status"]) != "approved" || auditCount(deleter.id) != before {
			t.Fatal("mixed-status deletion partially changed submissions or audit history")
		}
		out := call(deleter, "", Row{"ids": deleteIDs, "action": "delete"}, http.StatusOK)
		if integer(out["count"]) != 2 || auditCount(deleter.id) != before+2 {
			t.Fatal("deletion did not return or audit both submissions")
		}
		for _, id := range deleteIDs {
			if submission(id) != nil {
				t.Fatalf("deleted submission %d still exists", id)
			}
		}
	})
}
