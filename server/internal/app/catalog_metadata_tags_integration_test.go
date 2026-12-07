package app

import (
	"context"
	"fmt"
	"html"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func catalogMetadataTestRecord(t *testing.T, a *App, id int64) Row {
	t.Helper()
	record, err := catalogRecord(a.DB, "resources", id, false)
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func catalogMetadataAssertTags(t *testing.T, resource Row, tags ...string) {
	t.Helper()
	saved := strings.ToLower(str(resource["tags"]))
	for _, tag := range tags {
		if !strings.Contains(saved, strings.ToLower(tag)) {
			t.Errorf("resource tags %q omit %q", resource["tags"], tag)
		}
	}
}

func catalogMetadataAssertIndexed(t *testing.T, a *App, id int64, terms ...string) {
	t.Helper()
	for _, term := range terms {
		row, err := one(a.DB, "SELECT weight FROM ts_resource_search_terms WHERE resource_id=? AND term=?", id, []byte(strings.ToLower(term)))
		if err != nil || row == nil || integer(row["weight"]) <= 0 {
			t.Errorf("resource %d has no searchable term %q: row=%v, error=%v", id, term, row, err)
		}
	}
}

func catalogMetadataMockPreview(t *testing.T, a *App, link, title, description string) {
	t.Helper()
	a.HTTP = &http.Client{Transport: commerceFixtureTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.URL.String() != link {
			t.Fatalf("unexpected metadata request: %s %s", r.Method, r.URL)
		}
		body := `<div class="tgme_page_title">` + html.EscapeString(title) +
			`</div><div class="tgme_page_description">` + html.EscapeString(description) +
			`</div><div class="tgme_page_extra">123 members</div>`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
}

func TestCatalogMetadataSubmissionApprovalMySQL(t *testing.T) {
	for _, automatic := range []bool{false, true} {
		t.Run(fmt.Sprintf("automatic=%t", automatic), func(t *testing.T) {
			a := newCatalogKeywordSearchFixture(t)
			flag := "0"
			if automatic {
				flag = "1"
			}
			setSubmissionAutoReviewValue(t, a, settingSubmissionsAutoApprove, flag)
			const link = "https://t.me/metadata_submission_fixture"
			const title = "银杉机房开发交流群"
			description := strings.Repeat("这里是普通介绍。", 80) + " #筷子监听 #TG监听 #关键词监听 #筷子监听"
			catalogMetadataMockPreview(t, a, link, title, description)
			f := &botCommerceFixture{t: t, a: a, tgID: 8023456910, botID: 8023456911, nextMessage: 1000}
			a.TelegramCall = f.transport
			if err := a.handleUpdate(context.Background(),
				Row{"message": f.message(21, "/add @metadata_submission_fixture")},
				Row{"id": f.botID}); err != nil {
				t.Fatal(err)
			}
			submission, err := one(a.DB, "SELECT * FROM ts_submissions WHERE url_hash=?", hash(link))
			if err != nil || submission == nil {
				t.Fatalf("submission was not persisted: %v, %v", submission, err)
			}
			if automatic {
				if str(submission["status"]) != "approved" || integer(submission["resource_id"]) == 0 {
					t.Fatalf("automatic approval did not publish the submission: %v", submission)
				}
			} else {
				if str(submission["status"]) != "pending" {
					t.Fatalf("manual approval was bypassed: %v", submission)
				}
				submission, err = a.catalogReview(Row{"status": "approved"}, integer(submission["id"]), 0)
				if err != nil {
					t.Fatal(err)
				}
			}
			id := integer(submission["resource_id"])
			resource := catalogMetadataTestRecord(t, a, id)
			catalogMetadataAssertTags(t, resource, "筷子监听", "TG监听", "关键词监听")
			if strings.Count(str(resource["tags"]), "筷子监听") != 1 {
				t.Errorf("repeated description hashtags were not deduplicated: %q", resource["tags"])
			}
			if str(resource["title"]) != title || str(resource["description"]) != description {
				t.Error("metadata extraction changed the original title or description")
			}
			catalogMetadataAssertIndexed(t, a, id, "筷子监听", "关键词监听")
			assertCatalogKeywordResultIDs(t, searchCatalogKeywords(t, a, Row{"q": "筷子监听"}), id)
		})
	}
}

func TestCatalogMetadataAdminSaveMySQL(t *testing.T) {
	a := newCatalogKeywordSearchFixture(t)
	title := "星海观测社群｜" + strings.Repeat("中文资料归档", 15) + "｜银杉机房"
	resource, err := a.catalogSaveResource(Row{
		"title": title, "description": "中文交流资料 #天文观测 #星云图册", "tags": "人工整理",
		"url": "https://t.me/metadata_admin_fixture", "type": "channel",
	}, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	id := integer(resource["id"])
	catalogMetadataAssertTags(t, resource, "人工整理", "天文观测", "星云图册")
	if str(resource["title"]) != title {
		t.Fatalf("stored title was truncated: %q", resource["title"])
	}
	catalogMetadataAssertIndexed(t, a, id, "银杉机房", "天文观测", "星云图册")
	assertCatalogKeywordResultIDs(t, searchCatalogKeywords(t, a, Row{"q": "银杉机房"}), id)

	for _, kind := range []string{"channel", "group"} {
		t.Run(kind+" long title is shortened only in bot output", func(t *testing.T) {
			displayResource := resource
			if kind == "group" {
				var err error
				displayResource, err = a.catalogSaveResource(Row{
					"title": title, "description": "长标题群组夹具",
					"url": "https://t.me/metadata_long_title_group", "type": kind,
				}, 0, 0)
				if err != nil {
					t.Fatal(err)
				}
			}
			displayID := integer(displayResource["id"])
			result := searchCatalogKeywords(t, a, Row{"q": "银杉机房", "type": kind})
			assertCatalogKeywordResultIDs(t, result, displayID)
			rendered := a.renderSearch(Row{
				"id": "metadata-title-" + kind, "revision": 1, "page": 1,
				"query": "银杉机房", "type": kind,
			}, result)
			text := str(rendered["text"])
			if !strings.Contains(text, "…</a>") || strings.Contains(text, title) ||
				!strings.Contains(text, `<a href="`+str(displayResource["url"])+`">`) {
				t.Fatalf("bot title should be ellipsized without losing its full target URL: %s", text)
			}
			if str(catalogMetadataTestRecord(t, a, displayID)["title"]) != title {
				t.Fatal("bot rendering changed the stored full title")
			}
			catalogMetadataAssertIndexed(t, a, displayID, "银杉机房")
			assertCatalogKeywordResultIDs(t, searchCatalogKeywords(t, a, Row{"q": "银杉机房", "type": kind}), displayID)
		})
	}

	resource, err = a.catalogSaveResource(Row{
		"description": "修改后的简介 #天文观测 #远端星尘", "tags": str(resource["tags"]) + ",人工补充",
	}, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	catalogMetadataAssertTags(t, resource, "人工整理", "人工补充", "天文观测", "远端星尘")
	if strings.Count(str(resource["tags"]), "天文观测") != 1 {
		t.Errorf("editing duplicated an existing tag: %q", resource["tags"])
	}
	catalogMetadataAssertIndexed(t, a, id, "远端星尘")
	assertCatalogKeywordResultIDs(t, searchCatalogKeywords(t, a, Row{"q": "远端星尘"}), id)

	t.Run("website hashtags do not become Telegram resource tags", func(t *testing.T) {
		website, err := a.catalogSaveResource(Row{
			"title": "普通网站", "description": "网站简介 #不应成为标签", "tags": "人工网站",
			"url": "https://example.com/metadata", "type": "website",
		}, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if str(website["tags"]) != "人工网站" {
			t.Fatalf("Telegram tag extraction unexpectedly changed a website: %q", website["tags"])
		}
	})
}

func catalogMetadataTestAdmin(t *testing.T, a *App, tagsWritable bool) *Identity {
	t.Helper()
	name := "metadata_" + randomHex(6)
	adminID, err := catalogInsert(a.DB, "admins", Row{
		"username": name, "display_name": name, "password_hash": "", "status": 1, "is_super": false, "created_at": now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	tagsMode := "read"
	if tagsWritable {
		tagsMode = "write"
	}
	role, err := a.catalogSaveRole(Row{
		"name": name, "permissions": []any{"resources.read", "resources.update"},
		"fields": Row{"resources": Row{"url": "read", "title": "read", "description": "write", "tags": tagsMode}},
	}, adminID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.DB.Exec("INSERT INTO ts_admin_roles(admin_id,role_id) VALUES(?,?)", adminID, role["id"]); err != nil {
		t.Fatal(err)
	}
	access, err := a.AccessFor(adminID)
	if err != nil {
		t.Fatal(err)
	}
	return &Identity{ID: adminID, Access: access}
}

func TestCatalogMetadataRefreshFieldAccessMySQL(t *testing.T) {
	for _, tagsWritable := range []bool{false, true} {
		t.Run(fmt.Sprintf("tags_writable=%t", tagsWritable), func(t *testing.T) {
			a := newCatalogKeywordSearchFixture(t)
			admin := catalogMetadataTestAdmin(t, a, tagsWritable)
			const link = "https://t.me/metadata_refresh_tags_fixture"
			id := seedCatalogKeywordResource(t, a, Row{
				"url": link, "url_hash": hash(link), "title": "人工标题", "type": "group",
				"description": "原始简介", "tags": "人工刷新标签",
			}, true)
			description := strings.Repeat("普通介绍。", 110) + " #暮光观测 #极夜星云"
			catalogMetadataMockPreview(t, a, link, "远程标题不可写", description)
			result, err := a.refreshResourceMetadata(context.Background(), id, admin)
			if err != nil || !boolean(result["updated"]) {
				t.Fatalf("metadata refresh did not succeed: %v, %v", result, err)
			}
			resource := catalogMetadataTestRecord(t, a, id)
			if str(resource["description"]) != description || str(resource["title"]) != "人工标题" {
				t.Fatalf("refresh violated field permissions: %v", resource)
			}
			if tagsWritable {
				catalogMetadataAssertTags(t, resource, "人工刷新标签", "暮光观测", "极夜星云")
			} else if str(resource["tags"]) != "人工刷新标签" {
				t.Fatalf("description editor overwrote read-only tags: %q", resource["tags"])
			}
			// Search derives the new hashtags even when field-level permissions
			// prevent their materialization in the editable tags column.
			catalogMetadataAssertIndexed(t, a, id, "暮光观测", "极夜星云")
			assertCatalogKeywordResultIDs(t, searchCatalogKeywords(t, a, Row{"q": "暮光观测"}), id)
			result, err = a.refreshResourceMetadata(context.Background(), id, admin)
			if err != nil || boolean(result["updated"]) {
				t.Fatalf("identical metadata refresh was not a no-op: %v, %v", result, err)
			}
		})
	}
}

func TestCatalogMetadataAdminSaveFieldAccessMySQL(t *testing.T) {
	a := newCatalogKeywordSearchFixture(t)
	admin := catalogMetadataTestAdmin(t, a, false)
	id := seedCatalogKeywordResource(t, a, Row{
		"title": "字段权限夹具", "description": "原始简介", "tags": "仅管理员可编辑",
	}, true)
	resource, err := a.catalogSaveResourceWithAccess(Row{
		"description": strings.Repeat("简介内容。", 110) + "\n#虹光测绘",
	}, id, admin.ID, admin.Access)
	if err != nil {
		t.Fatal(err)
	}
	if str(resource["tags"]) != "仅管理员可编辑" {
		t.Fatalf("saving permitted description mutated read-only tags: %q", resource["tags"])
	}
	catalogMetadataAssertIndexed(t, a, id, "虹光测绘")
	assertCatalogKeywordResultIDs(t, searchCatalogKeywords(t, a, Row{"q": "虹光测绘"}), id)
}

func TestCatalogMetadataChannelEditMySQL(t *testing.T) {
	a := channelFixtureApp(t)
	const messageID int64 = 123
	channelFixtureUpdate(t, a, channelFixtureMessage(messageID, Row{
		"text": "完整频道帖子标题\n" + strings.Repeat("介绍内容。", 110) + "\n#海豚观测 #蓝鲸记录",
	}), 10001, false)
	post := channelFixturePost(t, a, messageID)
	resourceID := integer(post["resource_id"])
	resource := catalogMetadataTestRecord(t, a, resourceID)
	catalogMetadataAssertTags(t, resource, "海豚观测", "蓝鲸记录")
	catalogMetadataAssertIndexed(t, a, resourceID, "海豚观测", "蓝鲸记录")
	if err := catalogUpdate(a.DB, "resources", resourceID, Row{"tags": str(resource["tags"]) + ",人工保留"}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.DB.Exec("UPDATE ts_bot_channel_posts SET notice_state='done',notice_message_id=901 WHERE id=?", post["id"]); err != nil {
		t.Fatal(err)
	}
	channelFixtureUpdate(t, a, channelFixtureMessage(messageID, Row{
		"text":      "更新后的完整帖子标题\n" + strings.Repeat("更新内容。", 110) + "\n#海豚观测 #珊瑚档案",
		"edit_date": time.Now().Unix() + 10,
	}), 10002, true)
	resource = catalogMetadataTestRecord(t, a, resourceID)
	catalogMetadataAssertTags(t, resource, "人工保留", "海豚观测", "珊瑚档案")
	catalogMetadataAssertIndexed(t, a, resourceID, "珊瑚档案")
	if strings.Count(str(resource["tags"]), "海豚观测") != 1 {
		t.Errorf("channel edit duplicated an existing tag: %q", resource["tags"])
	}
	after := channelFixturePost(t, a, messageID)
	if str(after["notice_state"]) != "done" || integer(after["notice_message_id"]) != 901 ||
		integer(after["resource_id"]) != resourceID {
		t.Fatalf("channel edit restarted its receipt or created a new resource: %v", after)
	}
	assertCatalogKeywordResultIDs(t, searchCatalogKeywords(t, a, Row{"q": "珊瑚档案"}), resourceID)
}
