package app

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAutoApproveSettingsMySQL(t *testing.T) {
	a := newCatalogKeywordSearchFixture(t)
	a.Mux = http.NewServeMux()
	a.registerAdminCatalog()
	handler := a.Handler()
	type session struct{ token, csrf string }
	newSession := func(name string, super bool, fields Row) session {
		t.Helper()
		id, err := catalogInsert(a.DB, "admins", Row{
			"username": name, "display_name": name, "password_hash": "", "status": 1, "is_super": super, "created_at": now(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if !super {
			role, err := a.catalogSaveRole(Row{
				"name": name, "permissions": []any{"settings.read", "settings.update"}, "fields": Row{"settings": fields},
			}, id, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = a.DB.Exec("INSERT INTO ts_admin_roles(admin_id,role_id) VALUES(?,?)", id, role["id"]); err != nil {
				t.Fatal(err)
			}
		}
		s := session{randomHex(32), randomHex(24)}
		if _, err = a.catalogTransaction(func(tx *sql.Tx) (Row, error) {
			return nil, insertSession(tx, "admin", id, s.token, s.csrf)
		}); err != nil {
			t.Fatal(err)
		}
		return s
	}
	super := newSession("approve_settings_super", true, nil)
	noField := newSession("approve_settings_nofield", false, Row{"site_name": "read"})
	reader := newSession("approve_settings_reader", false, Row{settingSubmissionsAutoApprove: "read"})
	writer := newSession("approve_settings_writer", false, Row{settingSubmissionsAutoApprove: "write"})
	call := func(s session, method, body string, want int) Row {
		t.Helper()
		r := httptest.NewRequest(method, "https://example.com/admin/api/settings", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "https://example.com")
		r.Header.Set("X-CSRF-Token", s.csrf)
		r.AddCookie(&http.Cookie{Name: "starindex_admin", Value: s.token})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s returned %d, want %d: %s", method, w.Code, want, w.Body)
		}
		return object(decode(w.Body.String())["data"])
	}
	assertFlag := func(result Row, want string) {
		t.Helper()
		if value, ok := result[settingSubmissionsAutoApprove].(string); !ok || value != want {
			t.Fatalf("auto approval flag = %#v, want %q", result[settingSubmissionsAutoApprove], want)
		}
	}
	assertFlag(call(super, http.MethodGet, "", http.StatusOK), "0")
	assertFlag(call(reader, http.MethodGet, "", http.StatusOK), "0")
	if result := call(noField, http.MethodGet, "", http.StatusOK); result[settingSubmissionsAutoApprove] != nil {
		t.Fatalf("ungranted field was exposed: %#v", result)
	}
	call(noField, http.MethodPost, `{"submissions_auto_approve":"1"}`, http.StatusForbidden)
	call(reader, http.MethodPost, `{"submissions_auto_approve":"1"}`, http.StatusForbidden)
	call(super, http.MethodPost, `{"submissions_auto_approve":"2"}`, http.StatusUnprocessableEntity)
	assertFlag(call(super, http.MethodGet, "", http.StatusOK), "0")
	assertFlag(call(writer, http.MethodPost, `{"submissions_auto_approve":true}`, http.StatusOK), "1")
	assertFlag(call(reader, http.MethodGet, "", http.StatusOK), "1")
	assertFlag(call(super, http.MethodPost, `{"submissions_auto_approve":"0"}`, http.StatusOK), "0")
	assertFlag(call(reader, http.MethodGet, "", http.StatusOK), "0")
}
