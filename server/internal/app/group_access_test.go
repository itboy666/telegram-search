package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGroupAndRetiredFieldsMySQLFieldAccess(t *testing.T) {
	if os.Getenv("STARINDEX_TEST_MYSQL") != "1" {
		t.Skip("set STARINDEX_TEST_MYSQL=1 for isolated field-access fixtures")
	}
	root, _ := filepath.Abs("../../..")
	a, err := New(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.DB.Close() })
	a.TelegramCall = func(context.Context, string, Row) (Row, error) {
		t.Fatal("field access checks must not call Telegram")
		return nil, nil
	}
	tag := "go_group_access_" + randomHex(6)
	ids := map[string][]int64{}
	t.Cleanup(func() {
		for _, id := range ids["admins"] {
			_, _ = a.DB.Exec("DELETE FROM ts_audit_logs WHERE actor_id=?", id)
		}
		for _, table := range []string{"bot_groups", "resources", "roles", "admins"} {
			for _, id := range ids[table] {
				if _, err := a.DB.Exec("DELETE FROM ts_"+table+" WHERE id=?", id); err != nil {
					t.Error("field fixture cleanup", err)
				}
			}
		}
	})
	insert := func(table string, data Row) int64 {
		t.Helper()
		id, err := catalogInsert(a.DB, table, data)
		if err != nil {
			t.Fatal(err)
		}
		ids[table] = append(ids[table], id)
		return id
	}
	super := insert("admins", Row{"username": tag, "display_name": tag, "is_super": 1, "status": 1, "password_hash": "", "created_at": now()})
	operator := insert("admins", Row{"username": tag + "_op", "display_name": tag, "is_super": 0, "status": 1, "password_hash": "", "created_at": now()})
	role, err := a.catalogSaveRole(Row{
		"name": tag, "status": 1,
		"permissions": []any{"bot_groups.read", "bot_groups.update", "resources.read", "resources.update"},
		"fields": Row{
			"bot_groups": Row{"welcome_template": "write", "message_max_chars": "read"},
			"resources":  Row{"title": "write"},
		},
	}, super, 0)
	if err != nil {
		t.Fatal(err)
	}
	ids["roles"] = append(ids["roles"], integer(role["id"]))
	if _, err = a.DB.Exec("INSERT INTO ts_admin_roles(admin_id,role_id) VALUES(?,?)", operator, role["id"]); err != nil {
		t.Fatal(err)
	}
	fakeBot := int64(9_500_000_000_000) + int64(securityRandom(1_000_000_000))
	group := insert("bot_groups", Row{"bot_id": fakeBot, "chat_id": -fakeBot, "title": tag, "spam_enabled": 0, "created_at": now(), "updated_at": now()})
	link := "https://t.me/" + tag
	resource := insert("resources", Row{"title": tag, "url": link, "url_hash": hash(link), "type": "channel", "status": "published", "created_at": now(), "updated_at": now()})
	access, err := a.AccessFor(operator)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"search_enabled", "message_max_chars", "message_max_lines", "block_media", "block_forwards", "block_link_buttons", "block_repeats", "cleanup_service_messages", "spam_enabled", "spam_ban_users", "spam_block_contacts", "spam_block_checklists", "spam_block_external_replies", "spam_keywords", "last_block_reason", "last_blocked_at", "join_verify_mode", "join_timeout_seconds", "join_max_attempts", "join_failure_action", "welcome_enabled", "can_restrict"} {
		if err := access.CheckWrite("bot_groups", Row{field: 0}); err == nil {
			t.Fatal("ungranted group field was writable:", field)
		}
	}
	if err := access.CheckWrite("bot_groups", Row{"welcome_template": "欢迎 {{mention}}"}); err != nil {
		t.Fatal("explicitly granted field rejected", err)
	}
	superAccess, err := a.AccessFor(super)
	if err != nil {
		t.Fatal(err)
	}
	if err := superAccess.CheckWrite("bot_groups", Row{"search_enabled": 0}); err != nil {
		t.Fatal("super administrator cannot change group search setting", err)
	}
	for _, field := range []string{"spam_enabled", "spam_ban_users", "spam_block_contacts", "spam_block_checklists", "spam_block_external_replies", "spam_keywords"} {
		if err := superAccess.CheckWrite("bot_groups", Row{field: 0}); err != nil {
			t.Fatal("super administrator cannot change spam setting", field, err)
		}
	}
	for _, acc := range []*Access{access, superAccess} {
		if acc.CheckWrite("resources", Row{"like_count": 1000}) == nil || acc.CheckWrite("bot_groups", Row{"can_restrict": 1}) == nil {
			t.Fatal("system-derived count or capability became writable")
		}
		for _, field := range []string{"last_block_reason", "last_blocked_at"} {
			if acc.CheckWrite("bot_groups", Row{field: "manual value"}) == nil {
				t.Fatal("system-derived spam diagnostic became writable", field)
			}
		}
	}
	// Historical grants for a retired field must neither expose the field nor
	// prevent editing an existing role after the feature has been removed.
	if _, err := a.DB.Exec("INSERT INTO ts_role_fields(role_id,resource,field,can_read,can_write) VALUES(?,'resources','like_count',1,1)", role["id"]); err != nil {
		t.Fatal(err)
	}
	access, err = a.AccessFor(operator)
	if err != nil || access.CheckWrite("resources", Row{"like_count": 1}) == nil || catalogReadable(access, "resources", "like_count") {
		t.Fatal("historical role exposed a retired field", err)
	}
	roles, err := a.catalogRoles()
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range roles {
		if integer(row["id"]) == integer(role["id"]) && object(object(row["fields"])["resources"])["like_count"] != nil {
			t.Fatal("retired field remains in the role editor payload")
		}
	}
	if object(object(permissionCatalogJSON()["resources"])["fields"])["like_count"] != nil {
		t.Fatal("permission catalog advertises retired recommendations")
	}
	a.Register()
	session := func(id int64) (string, string) {
		t.Helper()
		token, csrf := randomHex(32), randomHex(24)
		tx, err := a.DB.Begin()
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
		return token, csrf
	}
	call := func(token, csrf, path string, body Row) (int, Row) {
		t.Helper()
		var payload bytes.Buffer
		method := http.MethodGet
		if body != nil {
			method = http.MethodPost
			_ = json.NewEncoder(&payload).Encode(body)
		}
		req := httptest.NewRequest(method, path, &payload)
		req.AddCookie(&http.Cookie{Name: "starindex_admin", Value: token})
		req.Header.Set("X-CSRF-Token", csrf)
		rec := httptest.NewRecorder()
		a.Handler().ServeHTTP(rec, req)
		result := Row{}
		_ = json.Unmarshal(rec.Body.Bytes(), &result)
		return rec.Code, object(result["data"])
	}
	token, csrf := session(operator)
	if status, _ := call(token, csrf, "/admin/api/bot-groups/"+str(group), Row{"message_max_chars": 100}); status != 403 {
		t.Fatal("HTTP allowed ungranted group field", status)
	}
	for _, field := range []string{"search_enabled", "message_max_lines", "block_link_buttons", "block_repeats", "cleanup_service_messages", "spam_enabled", "spam_ban_users", "spam_block_contacts", "spam_block_checklists", "spam_block_external_replies", "spam_keywords"} {
		if status, _ := call(token, csrf, "/admin/api/bot-groups/"+str(group), Row{field: 1}); status != 403 {
			t.Fatal("HTTP allowed ungranted new group rule", field, status)
		}
	}
	if status, _ := call(token, csrf, "/admin/api/bot-groups/"+str(group), Row{"welcome_template": "欢迎 {{mention}}"}); status != 200 {
		t.Fatal("HTTP rejected granted welcome field", status)
	}
	status, page := call(token, csrf, "/admin/api/bot-groups?id="+str(group), nil)
	items := rowsOf(page["items"])
	if status != 200 || len(items) != 1 || len(items[0]) != 3 || items[0]["join_verify_mode"] != nil || items[0]["spam_ban_users"] != nil {
		t.Fatal("group response exposed hidden policy fields")
	}
	if _, err = a.catalogSaveRole(Row{
		"name": tag, "status": 1,
		"permissions": []any{"bot_groups.read", "bot_groups.update", "resources.read", "resources.update"},
		"fields": Row{
			"bot_groups": Row{"welcome_template": "write", "message_max_chars": "read", "search_enabled": "write", "spam_enabled": "write", "spam_ban_users": "write", "spam_keywords": "write"},
			"resources":  Row{"title": "write"},
		},
	}, super, integer(role["id"])); err != nil {
		t.Fatal(err)
	}
	if status, data := call(token, csrf, "/admin/api/bot-groups/"+str(group), Row{"search_enabled": 0}); status != 200 || integer(data["search_enabled"]) != 0 {
		t.Fatal("HTTP rejected granted group search switch", status, data)
	}
	if status, _ := call(token, csrf, "/admin/api/bot-groups/"+str(group), Row{"search_enabled": 2}); status != 422 {
		t.Fatal("HTTP accepted invalid group search setting", status)
	}
	disabled, err := one(a.DB, "SELECT search_enabled FROM ts_bot_groups WHERE id=?", group)
	if err != nil || integer(disabled["search_enabled"]) != 0 {
		t.Fatal("group search switch did not persist its disabled state", disabled, err)
	}
	if status, data := call(token, csrf, "/admin/api/bot-groups/"+str(group), Row{"spam_enabled": 0, "spam_keywords": "  推广代理\r\n购买账号\n推广代理\n"}); status != 200 || integer(data["spam_enabled"]) != 0 || str(data["spam_keywords"]) != "推广代理\n购买账号" {
		t.Fatal("HTTP rejected granted spam fields or failed keyword normalization", status, data)
	}
	if status, _ := call(token, csrf, "/admin/api/bot-groups/"+str(group), Row{"spam_enabled": 2}); status != 422 {
		t.Fatal("HTTP accepted invalid spam switch", status)
	}
	savedSpam, err := one(a.DB, "SELECT spam_enabled,spam_keywords FROM ts_bot_groups WHERE id=?", group)
	if err != nil || integer(savedSpam["spam_enabled"]) != 0 || str(savedSpam["spam_keywords"]) != "推广代理\n购买账号" {
		t.Fatal("spam settings did not persist", savedSpam, err)
	}
	if status, data := call(token, csrf, "/admin/api/bot-groups/"+str(group), Row{"spam_ban_users": 1}); status != 200 || integer(data["spam_ban_users"]) != 1 {
		t.Fatal("HTTP rejected granted spam ban preference while spam protection is paused", status, data)
	}
	if status, _ := call(token, csrf, "/admin/api/bot-groups/"+str(group), Row{"spam_ban_users": 2}); status != 422 {
		t.Fatal("HTTP accepted invalid spam ban switch", status)
	}
	status, page = call(token, csrf, "/admin/api/bot-groups?id="+str(group), nil)
	items = rowsOf(page["items"])
	if status != 200 || len(items) != 1 || integer(items[0]["spam_ban_users"]) != 1 || items[0]["last_block_reason"] != nil || items[0]["last_blocked_at"] != nil {
		t.Fatal("granted spam ban field is unreadable or ungranted diagnostics leaked", status, page)
	}
	savedSpam, err = one(a.DB, "SELECT spam_enabled,spam_ban_users FROM ts_bot_groups WHERE id=?", group)
	if err != nil || integer(savedSpam["spam_enabled"]) != 0 || integer(savedSpam["spam_ban_users"]) != 1 {
		t.Fatal("paused spam protection erased ban preference", savedSpam, err)
	}
	// Only the positive activation path may query simulated capabilities. An
	// administrator's field grant must not bypass the bot's actual rights.
	restrictAllowed, capabilityCalls := false, 0
	a.TelegramCall = func(_ context.Context, method string, params Row) (Row, error) {
		if integer(params["chat_id"]) != -fakeBot {
			t.Fatal("capability check targeted a different group", method, params)
		}
		capabilityCalls++
		switch method {
		case "getChat":
			return Row{"id": -fakeBot, "type": "supergroup"}, nil
		case "getChatMember":
			if integer(params["user_id"]) != fakeBot {
				t.Fatal("capability check targeted a real member", params)
			}
			return Row{"status": "administrator", "can_delete_messages": true, "can_restrict_members": restrictAllowed}, nil
		default:
			t.Fatal("field access test attempted a Telegram mutation", method)
			return nil, nil
		}
	}
	if status, _ := call(token, csrf, "/admin/api/bot-groups/"+str(group), Row{"spam_enabled": 1}); status != 422 {
		t.Fatal("HTTP enabled spam bans without restriction permission", status)
	}
	savedSpam, err = one(a.DB, "SELECT spam_enabled,spam_ban_users FROM ts_bot_groups WHERE id=?", group)
	if err != nil || integer(savedSpam["spam_enabled"]) != 0 || integer(savedSpam["spam_ban_users"]) != 1 {
		t.Fatal("failed activation changed saved spam settings", savedSpam, err)
	}
	restrictAllowed = true
	if status, data := call(token, csrf, "/admin/api/bot-groups/"+str(group), Row{"spam_enabled": 1, "spam_ban_users": 1}); status != 200 || integer(data["spam_enabled"]) != 1 || integer(data["spam_ban_users"]) != 1 {
		t.Fatal("HTTP rejected granted spam ban activation with sufficient bot permissions", status, data)
	}
	if capabilityCalls != 4 {
		t.Fatal("activation did not recheck both group and bot permissions", capabilityCalls)
	}
	a.TelegramCall = func(context.Context, string, Row) (Row, error) {
		t.Fatal("rejected field mutations must not call Telegram")
		return nil, nil
	}
	if status, data := call(token, csrf, "/admin/api/bot-groups/"+str(group), Row{"spam_ban_users": 0, "spam_enabled": 1}); status != 200 || integer(data["spam_ban_users"]) != 0 {
		t.Fatal("HTTP must allow disabling bans without querying Telegram capabilities", status, data)
	}
	savedSpam, err = one(a.DB, "SELECT spam_enabled,spam_ban_users FROM ts_bot_groups WHERE id=?", group)
	if err != nil || integer(savedSpam["spam_enabled"]) != 1 || integer(savedSpam["spam_ban_users"]) != 0 {
		t.Fatal("disabling bans changed spam deletion preference or failed to persist", savedSpam, err)
	}
	for _, id := range []int64{operator, super} {
		token, csrf := session(id)
		if status, _ := call(token, csrf, "/admin/api/resources/"+str(resource), Row{"like_count": 999}); status != 403 {
			t.Fatal("HTTP accepted recommendation count mutation", status)
		}
		for _, field := range []string{"last_block_reason", "last_blocked_at"} {
			if status, _ := call(token, csrf, "/admin/api/bot-groups/"+str(group), Row{field: "manual value"}); status != 403 {
				t.Fatal("HTTP accepted spam diagnostic mutation", field, status)
			}
		}
	}
	stored, err := one(a.DB, "SELECT like_count FROM ts_resources WHERE id=?", resource)
	if err != nil || integer(stored["like_count"]) != 0 {
		t.Fatal("rejected recommendation count changed the database", err)
	}
}

func TestGroupSpamSettingsValidation(t *testing.T) {
	for _, field := range []string{"spam_enabled", "spam_ban_users", "spam_block_contacts", "spam_block_checklists", "spam_block_external_replies"} {
		for _, value := range []any{0, 1, "0", "1", true, false} {
			if _, err := validateGroupSettings(Row{field: value}); err != nil {
				t.Fatal("valid spam switch rejected", field, value, err)
			}
		}
		for _, value := range []any{-1, 2, "true", "1.0", nil} {
			if _, err := validateGroupSettings(Row{field: value}); err == nil {
				t.Fatal("invalid spam switch accepted", field, value)
			}
		}
	}
	normalized, err := validateGroupSettings(Row{"spam_keywords": "  推广代理 \r\n购买账号\n推广代理\n\n"})
	if err != nil || str(normalized["spam_keywords"]) != "推广代理\n购买账号" {
		t.Fatal("spam keywords were not trimmed and deduplicated", normalized, err)
	}
	fiftyOne := make([]string, 51)
	for i := range fiftyOne {
		fiftyOne[i] = "关键词" + str(i)
	}
	for _, value := range []any{"单", strings.Repeat("字", 61), strings.Join(fiftyOne, "\n"), strings.Repeat(" ", 2001), 42} {
		if _, err := validateGroupSettings(Row{"spam_keywords": value}); err == nil {
			t.Fatal("invalid spam keywords accepted", value)
		}
	}
	for _, value := range []string{"", strings.Repeat("字", 60), strings.Join(fiftyOne[:50], "\n")} {
		if _, err := validateGroupSettings(Row{"spam_keywords": value}); err != nil {
			t.Fatal("valid spam keywords rejected", err)
		}
	}
	for _, field := range []string{"last_block_reason", "last_blocked_at"} {
		if _, err := validateGroupSettings(Row{field: "manual value"}); err == nil {
			t.Fatal("readonly spam diagnostics accepted as settings", field)
		}
	}
}
