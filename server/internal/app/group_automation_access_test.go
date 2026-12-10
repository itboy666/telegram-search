package app

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type groupAutomationTestSession struct{ token, csrf string }

func TestGroupAutomationHTTPMySQLFieldAccessAndOwnership(t *testing.T) {
	a := newCatalogKeywordSearchFixture(t)
	a.Mux = http.NewServeMux()
	a.Register()
	a.TelegramCall = func(context.Context, string, Row) (Row, error) {
		t.Fatal("automation administration must not contact Telegram")
		return nil, nil
	}
	handler := a.Handler()
	newSession := func(name string, super bool, permissions []any, fields Row) groupAutomationTestSession {
		t.Helper()
		id, err := catalogInsert(a.DB, "admins", Row{
			"username": name, "display_name": name, "password_hash": "", "status": 1, "is_super": super, "created_at": now(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if !super {
			role, err := a.catalogSaveRole(Row{"name": name, "permissions": permissions, "fields": fields}, id, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.DB.Exec("INSERT INTO ts_admin_roles(admin_id,role_id) VALUES(?,?)", id, role["id"]); err != nil {
				t.Fatal(err)
			}
		}
		s := groupAutomationTestSession{randomHex(32), randomHex(24)}
		if _, err := a.catalogTransaction(func(tx *sql.Tx) (Row, error) {
			return nil, insertSession(tx, "admin", id, s.token, s.csrf)
		}); err != nil {
			t.Fatal(err)
		}
		return s
	}
	call := func(t *testing.T, s groupAutomationTestSession, method, path string, body Row, want int) Row {
		t.Helper()
		payload := ""
		if body != nil {
			payload = encode(body)
		}
		request := httptest.NewRequest(method, "https://example.com"+path, strings.NewReader(payload))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Origin", "https://example.com")
		if s.token != "" {
			request.AddCookie(&http.Cookie{Name: "starindex_admin", Value: s.token})
			request.Header.Set("X-CSRF-Token", s.csrf)
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		if recorder.Code != want {
			t.Fatalf("%s %s returned %d, want %d: %s", method, path, recorder.Code, want, recorder.Body)
		}
		return object(decode(recorder.Body.String())["data"])
	}
	super := newSession("automation_super", true, nil, nil)
	readActions := []any{"group_announcements.read", "group_replies.read", "bot_groups.read", "settings.read"}
	observer := newSession("automation_observer", false, readActions, Row{
		"group_announcements": Row{"title": "read"}, "group_replies": Row{"keyword": "read"}, "settings": Row{"site_name": "read"},
	})
	metadataReader := newSession("automation_metadata", false, readActions, Row{
		"group_announcements": Row{"quota_limit": "read", "enabled": "read"},
		"group_replies":       Row{"enabled": "read"},
		"bot_groups":          Row{"announcements_enabled": "read", "keyword_replies_enabled": "read", "announcement_limit": "read"},
		"settings":            Row{settingGroupAnnouncementFreeLimit: "read"},
	})
	contentEditor := newSession("automation_editor", false, []any{
		"group_announcements.read", "group_announcements.update", "group_replies.read", "group_replies.update",
	}, Row{
		"group_announcements": Row{"content": "write"}, "group_replies": Row{"content": "write"},
	})
	settingsReader := newSession("automation_settings_reader", false, []any{"settings.read", "settings.update"}, Row{
		"settings": Row{settingGroupAnnouncementFreeLimit: "read"},
	})
	settingsWriter := newSession("automation_settings_writer", false, []any{"settings.read", "settings.update"}, Row{
		"settings": Row{settingGroupAnnouncementFreeLimit: "write"},
	})
	groupEditor := newSession("automation_group_editor", false, []any{"bot_groups.read", "bot_groups.update"}, Row{
		"bot_groups": Row{"announcement_limit": "write", "announcements_enabled": "read"},
	})
	botID := int64(981234001)
	group, err := a.rememberSecurityGroup(botID, Row{"id": -981234001, "title": "Automation HTTP fixture", "type": "supergroup"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	otherGroup, err := a.rememberSecurityGroup(botID, Row{"id": -981234002, "title": "Other HTTP fixture", "type": "supergroup"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	groupPath := "/admin/api/bot-groups/" + str(group["id"])
	otherPath := "/admin/api/bot-groups/" + str(otherGroup["id"])
	announcements, replies := groupPath+"/announcements", groupPath+"/replies"
	announcement := call(t, super, http.MethodPost, announcements, Row{"title": "公开标题", "content": "隐藏定时消息正文", "enabled": 0}, http.StatusOK)
	reply := call(t, super, http.MethodPost, replies, Row{"keyword": "帮助", "content": "隐藏关键词回复正文", "enabled": 1}, http.StatusOK)
	announcementPath, replyPath := announcements+"/"+str(announcement["id"]), replies+"/"+str(reply["id"])

	t.Run("read projection covers records and metadata", func(t *testing.T) {
		for _, endpoint := range []struct {
			path, field, expected string
		}{
			{announcements, "title", "公开标题"},
			{replies, "keyword", "帮助"},
		} {
			result := call(t, observer, http.MethodGet, endpoint.path, nil, http.StatusOK)
			items := rowsOf(result["items"])
			if len(items) != 1 || len(items[0]) != 2 || str(items[0][endpoint.field]) != endpoint.expected {
				t.Fatal("field-restricted list exposed or omitted rule fields", result)
			}
			if _, exists := result["enabled"]; exists {
				t.Fatal("ungranted group switch leaked through metadata", result)
			}
			if _, exists := result["limit"]; exists {
				t.Fatal("ungranted group quota leaked through metadata", result)
			}
		}
		result := call(t, metadataReader, http.MethodGet, announcements, nil, http.StatusOK)
		if integer(result["limit"]) != 5 || result["enabled"] != false || integer(rowsOf(result["items"])[0]["enabled"]) != 0 {
			t.Fatal("granted quota and group/task switches were not projected", result)
		}
		if rowsOf(result["items"])[0]["content"] != nil {
			t.Fatal("metadata grant exposed content", result)
		}
		result = call(t, metadataReader, http.MethodGet, replies, nil, http.StatusOK)
		if result["enabled"] != false || integer(rowsOf(result["items"])[0]["enabled"]) != 1 || rowsOf(result["items"])[0]["content"] != nil {
			t.Fatal("reply metadata does not respect field grants", result)
		}
		call(t, groupAutomationTestSession{}, http.MethodGet, announcements, nil, http.StatusUnauthorized)
		call(t, observer, http.MethodPost, announcements, Row{"title": "拒绝创建", "content": "正文"}, http.StatusForbidden)
		call(t, observer, http.MethodDelete, replyPath, nil, http.StatusForbidden)
	})

	t.Run("write grants remain narrow", func(t *testing.T) {
		for _, path := range []string{announcementPath, replyPath} {
			result := call(t, contentEditor, http.MethodPost, path, Row{"content": "授权修改后的正文"}, http.StatusOK)
			if len(result) != 2 || str(result["content"]) != "授权修改后的正文" {
				t.Fatal("mutation response leaked fields outside content grant", result)
			}
			call(t, contentEditor, http.MethodPost, path, Row{"enabled": 0}, http.StatusForbidden)
		}
		call(t, contentEditor, http.MethodPost, announcements, Row{"content": "没有创建动作权限"}, http.StatusForbidden)
		call(t, contentEditor, http.MethodPost, replies, Row{"content": "没有创建动作权限"}, http.StatusForbidden)
		call(t, super, http.MethodPost, announcementPath, Row{"quota_limit": 100}, http.StatusForbidden)
		call(t, super, http.MethodPost, replyPath, Row{"hit_count": 100}, http.StatusForbidden)
		call(t, super, http.MethodPost, announcements, Row{"group_id": otherGroup["id"], "title": "伪造归属", "content": "正文"}, http.StatusForbidden)
		call(t, super, http.MethodPost, replies, Row{"group_id": otherGroup["id"], "keyword": "伪造归属", "content": "正文"}, http.StatusForbidden)
		call(t, groupEditor, http.MethodPost, groupPath, Row{"announcements_enabled": 1}, http.StatusForbidden)
	})

	t.Run("item routes cannot mutate another group or create", func(t *testing.T) {
		for _, item := range []struct {
			suffix, id, table string
		}{
			{"/announcements/", str(announcement["id"]), "ts_bot_group_announcements"},
			{"/replies/", str(reply["id"]), "ts_bot_group_reply_rules"},
		} {
			call(t, super, http.MethodPost, otherPath+item.suffix+item.id, Row{"content": "跨群改写"}, http.StatusNotFound)
			call(t, super, http.MethodDelete, otherPath+item.suffix+item.id, nil, http.StatusNotFound)
			for _, invalid := range []string{"0", "-1", "invalid", "987654321"} {
				call(t, super, http.MethodPost, groupPath+item.suffix+invalid, Row{"content": "更新路由不能新建"}, http.StatusNotFound)
			}
			total, err := cCount(a.DB, "SELECT COUNT(*) FROM "+item.table+" WHERE group_id=?", group["id"])
			if err != nil || total != 1 {
				t.Fatal("invalid or cross-group item routes changed record count", item.table, total, err)
			}
		}
		call(t, super, http.MethodDelete, replyPath, nil, http.StatusOK)
		call(t, super, http.MethodDelete, announcementPath, nil, http.StatusOK)
	})

	t.Run("global quota and nullable group override", func(t *testing.T) {
		const settingsPath = "/admin/api/settings"
		result := call(t, super, http.MethodGet, settingsPath, nil, http.StatusOK)
		if str(result[settingGroupAnnouncementFreeLimit]) != "5" {
			t.Fatal("default free quota must be five tasks", result)
		}
		result = call(t, observer, http.MethodGet, settingsPath, nil, http.StatusOK)
		if _, exists := result[settingGroupAnnouncementFreeLimit]; exists {
			t.Fatal("settings response exposed hidden global quota", result)
		}
		call(t, settingsReader, http.MethodPost, settingsPath, Row{settingGroupAnnouncementFreeLimit: 7}, http.StatusForbidden)
		for _, invalid := range []any{-1, 101, 1.5, true, "05", nil} {
			call(t, settingsWriter, http.MethodPost, settingsPath, Row{settingGroupAnnouncementFreeLimit: invalid}, http.StatusUnprocessableEntity)
		}
		for _, valid := range []int{0, 100, 7} {
			result = call(t, settingsWriter, http.MethodPost, settingsPath, Row{settingGroupAnnouncementFreeLimit: valid}, http.StatusOK)
			if str(result[settingGroupAnnouncementFreeLimit]) != str(valid) {
				t.Fatal("valid quota did not persist", valid, result)
			}
		}
		result = call(t, metadataReader, http.MethodGet, announcements, nil, http.StatusOK)
		if integer(result["limit"]) != 7 {
			t.Fatal("group did not inherit updated global quota", result)
		}
		result = call(t, groupEditor, http.MethodPost, groupPath, Row{"announcement_limit": 2}, http.StatusOK)
		if integer(result["announcement_limit"]) != 2 {
			t.Fatal("single-group quota did not persist", result)
		}
		result = call(t, metadataReader, http.MethodGet, announcements, nil, http.StatusOK)
		if integer(result["limit"]) != 2 {
			t.Fatal("group override was not effective", result)
		}
		result = call(t, groupEditor, http.MethodPost, groupPath, Row{"announcement_limit": nil}, http.StatusOK)
		if value, exists := result["announcement_limit"]; !exists || value != nil {
			t.Fatal("nullable group override could not be cleared", result)
		}
		result = call(t, metadataReader, http.MethodGet, announcements, nil, http.StatusOK)
		if integer(result["limit"]) != 7 {
			t.Fatal("cleared group override did not inherit global quota", result)
		}
		for _, invalid := range []any{-1, 101, "1.5"} {
			call(t, groupEditor, http.MethodPost, groupPath, Row{"announcement_limit": invalid}, http.StatusUnprocessableEntity)
		}
		call(t, super, http.MethodPost, groupPath, Row{"announcements_enabled": 1, "keyword_replies_enabled": 1, "search_enabled": 0}, http.StatusOK)
		result = call(t, metadataReader, http.MethodGet, announcements, nil, http.StatusOK)
		if result["enabled"] != true {
			t.Fatal("group announcement switch was not saved", result)
		}
		result = call(t, metadataReader, http.MethodGet, replies, nil, http.StatusOK)
		if result["enabled"] != true {
			t.Fatal("group reply switch was not saved", result)
		}
	})
}
