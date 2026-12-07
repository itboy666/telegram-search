package app

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestTelegramMetadataRefreshParsing(t *testing.T) {
	for extra, want := range map[string]int64{
		"1 member": 1, "1,234 subscribers": 1234, "3 456 members, 24 online": 3456,
		"0 members": 0, "52 online": 0, "1.2K subscribers": 0, "999999999999999999999 subscribers": 0,
	} {
		if _, got := telegramMetadataStat(extra); got != want {
			t.Errorf("count for %q = %d, want %d", extra, got, want)
		}
	}
	post, err := parseTelegramMetadata(`<div class="tgme_widget_message" data-post="metadata_fixture/12"><div class="tgme_widget_message_photo_wrap"></div><div class="tgme_widget_message_owner_name">频道作者</div></div>`, "https://t.me/metadata_fixture/12")
	if err != nil || str(post["title"]) != "频道作者" || !boolean(post["title_fallback"]) {
		t.Fatalf("post author fallback not marked: %v, %v", post, err)
	}
	page, err := parseTelegramMetadata(`<meta property="og:title" content="Telegram: View @metadata_fixture"><div class="tgme_page_title">真实频道名称</div>`, "https://t.me/metadata_fixture")
	if err != nil || str(page["title"]) != "真实频道名称" || boolean(page["title_fallback"]) {
		t.Fatalf("actual page title not preferred to generic OpenGraph title: %v, %v", page, err)
	}
}

func TestAdminResourceMetadataRefreshMySQL(t *testing.T) {
	a := newCatalogKeywordSearchFixture(t)
	a.Mux = http.NewServeMux()
	a.registerAdminResourceMetadataRefresh()
	const link = "https://t.me/metadata_fixture"
	const post = "https://t.me/metadata_fixture/12"
	const preview = `<div class="tgme_page_title">香港服务器</div><div class="tgme_page_description">合适的新描述</div><div class="tgme_page_extra">1 234 subscribers</div>`
	var outgoing int
	var beforePreview func()
	a.HTTP = &http.Client{Transport: commerceFixtureTransport(func(r *http.Request) (*http.Response, error) {
		outgoing++
		if beforePreview != nil {
			beforePreview()
		}
		html := preview
		switch r.URL.String() {
		case link:
		case post + "?embed=1&mode=tme":
			html = `<div class="tgme_widget_message" data-post="metadata_fixture/12"><div class="tgme_widget_message_photo_wrap"></div><div class="tgme_widget_message_owner_name">频道作者</div></div>`
		default:
			t.Fatalf("unexpected metadata request: %s", r.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(html)), Header: make(http.Header)}, nil
	})}

	type session struct{ token, csrf string }
	newSession := func(name string, fields Row, super bool) session {
		t.Helper()
		admin, err := catalogInsert(a.DB, "admins", Row{
			"username": name, "display_name": name, "password_hash": "", "status": 1, "is_super": super, "created_at": now(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if !super {
			role, err := a.catalogSaveRole(Row{
				"name": name, "permissions": []any{"resources.read", "resources.update"}, "fields": Row{"resources": fields},
			}, admin, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = a.DB.Exec("INSERT INTO ts_admin_roles(admin_id,role_id) VALUES(?,?)", admin, role["id"]); err != nil {
				t.Fatal(err)
			}
		}
		s := session{randomHex(32), randomHex(24)}
		tx, err := a.DB.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err = insertSession(tx, "admin", admin, s.token, s.csrf); err == nil {
			err = tx.Commit()
		}
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	super := newSession("refresh_super", nil, true)
	titleOnly := newSession("refresh_title", Row{"url": "read", "title": "write", "description": "read"}, false)
	typeOnly := newSession("refresh_type", Row{"url": "read", "type": "write"}, false)
	noURL := newSession("refresh_without_url", Row{"title": "write"}, false)
	noFields := newSession("refresh_without_fields", Row{"url": "read", "title": "read"}, false)
	call := func(id int64, s session, body string, status int) Row {
		t.Helper()
		r := httptest.NewRequest("POST", fmt.Sprintf("/admin/api/resources/%d/refresh", id), strings.NewReader(body))
		if s.token != "" {
			r.AddCookie(&http.Cookie{Name: "starindex_admin", Value: s.token})
			r.Header.Set("X-CSRF-Token", s.csrf)
		}
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("refresh returned %d, want %d: %s", w.Code, status, w.Body)
		}
		return object(decode(w.Body.String())["data"])
	}
	read := func(id int64) Row {
		t.Helper()
		row, err := catalogRecord(a.DB, "resources", id, false)
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	id := seedCatalogKeywordResource(t, a, Row{
		"url": link, "url_hash": hash(link), "title": "原有标题", "description": "已有介绍", "tags": "编辑标签",
		"type": "other", "members": 37,
	}, true)
	call(id, session{}, `{}`, 401)
	call(id, session{token: super.token}, `{}`, 403)
	call(id, noURL, `{}`, 403)
	call(id, noFields, `{}`, 403)
	call(id, super, `{"url":"https://example.test"}`, 422)
	for _, rawURL := range []string{"https://t.me/+metadata_invitation", "https://example.test/"} {
		other := seedCatalogKeywordResource(t, a, Row{"url": rawURL, "url_hash": hash(rawURL), "title": "其他链接"}, true)
		call(other, super, `{}`, 422)
	}
	if outgoing != 0 {
		t.Fatal("rejected requests should not fetch metadata")
	}

	if !boolean(call(id, titleOnly, `{}`, 200)["updated"]) {
		t.Fatal("permitted title refresh failed")
	}
	row := read(id)
	if str(row["title"]) != "香港服务器" || str(row["description"]) != "已有介绍" || integer(row["members"]) != 37 || str(row["type"]) != "other" {
		t.Fatalf("restricted fields were not enforced: %v", row)
	}
	assertCatalogKeywordResultIDs(t, searchCatalogKeywords(t, a, Row{"q": "香港 server"}), id)
	if !boolean(call(id, super, `{}`, 200)["updated"]) {
		t.Fatal("permitted description and member refresh failed")
	}
	row = read(id)
	if str(row["description"]) != "合适的新描述" || integer(row["members"]) != 1234 || str(row["tags"]) != "编辑标签" || str(row["type"]) != "channel" {
		t.Fatalf("refresh saved unexpected data: %v", row)
	}
	if boolean(call(id, super, `{}`, 200)["updated"]) {
		t.Fatal("unchanged preview should be a no-op")
	}

	postID := seedCatalogKeywordResource(t, a, Row{
		"url": post, "url_hash": hash(post), "title": "人工标注的帖子标题", "description": "已有简介", "members": 42,
	}, true)
	if boolean(call(postID, super, `{}`, 200)["updated"]) || str(read(postID)["title"]) != "人工标注的帖子标题" {
		t.Fatal("title fallback should preserve author-provided metadata")
	}
	if boolean(call(postID, typeOnly, `{}`, 200)["updated"]) || str(read(postID)["type"]) != "channel" {
		t.Fatal("refresh should preserve a concrete type")
	}
	if err := catalogUpdate(a.DB, "resources", postID, Row{"type": "other"}); err != nil {
		t.Fatal(err)
	}
	if !boolean(call(postID, typeOnly, `{}`, 200)["updated"]) {
		t.Fatal("a type-only editor should be able to classify an unknown resource")
	}
	if row := read(postID); str(row["type"]) != "article" || str(row["title"]) != "人工标注的帖子标题" {
		t.Fatalf("type-only refresh should update only the type, not metadata: %v", row)
	}
	beforePreview = func() {
		if _, err := a.DB.Exec("UPDATE ts_resources SET description='同时修改的内容' WHERE id=?", id); err != nil {
			t.Fatal(err)
		}
	}
	call(id, super, `{}`, 409)
	if str(read(id)["description"]) != "同时修改的内容" {
		t.Fatal("refresh should not overwrite a concurrent edit")
	}
}
