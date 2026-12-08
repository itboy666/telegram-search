package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

const channelFixtureBotID int64 = 9912345678
const channelFixtureChatID int64 = -1009912345678

func channelFixtureApp(t *testing.T) *App {
	t.Helper()
	a := newCatalogKeywordSearchFixture(t)
	if _, err := a.DB.Exec(`INSERT INTO ts_bot_channels
		(bot_id,chat_id,username,title,enabled,status,ingestion_ready,rights_checked_at,created_at,updated_at)
		VALUES(?,?,?,'频道夹具',1,'administrator',1,?,?,?)`, channelFixtureBotID, channelFixtureChatID, "channel_fixture", time.Now().Unix(), now(), now()); err != nil {
		t.Fatal(err)
	}
	a.TelegramCall = func(context.Context, string, Row) (Row, error) {
		return nil, errors.New("ingestion must not call Telegram")
	}
	return a
}

func channelFixtureMessage(messageID int64, extra Row) Row {
	return catalogMerge(Row{
		"message_id": messageID, "date": time.Now().Unix(),
		"chat": Row{"id": channelFixtureChatID, "type": "channel", "username": "channel_fixture", "title": "频道夹具"},
		"text": fmt.Sprintf("频道收录夹具消息%d", messageID),
	}, extra)
}

func channelFixtureUpdate(t *testing.T, a *App, message Row, updateID int64, edited bool) {
	t.Helper()
	field := "channel_post"
	if edited {
		field = "edited_channel_post"
	}
	if err := a.handleUpdate(context.Background(), Row{"update_id": updateID, field: message}, Row{"id": channelFixtureBotID}); err != nil {
		t.Fatal(err)
	}
}

func channelFixturePost(t *testing.T, a *App, messageID int64) Row {
	t.Helper()
	row, err := one(a.DB, "SELECT * FROM ts_bot_channel_posts WHERE bot_id=? AND chat_id=? AND message_id=?", channelFixtureBotID, channelFixtureChatID, messageID)
	if err != nil || row == nil {
		t.Fatalf("channel post %d not tracked: %v", messageID, err)
	}
	return row
}

func TestChannelIngestionMySQL(t *testing.T) {
	a := channelFixtureApp(t)
	var updateID int64 = 1000
	update := func(message Row, edited bool) {
		t.Helper()
		updateID++
		channelFixtureUpdate(t, a, message, updateID, edited)
	}
	count := func(table string) int64 {
		t.Helper()
		n, err := cCount(a.DB, "SELECT COUNT(*) FROM ts_"+table)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}

	t.Run("scope and own notices cannot enter the catalog", func(t *testing.T) {
		for _, message := range []Row{
			channelFixtureMessage(1, Row{"chat": Row{"id": channelFixtureChatID - 1, "type": "channel", "username": "not_enabled"}}),
			channelFixtureMessage(2, Row{"chat": Row{"id": channelFixtureChatID, "type": "channel"}}),
			channelFixtureMessage(3, Row{"chat": Row{"id": channelFixtureChatID, "type": "supergroup", "username": "channel_fixture"}}),
			channelFixtureMessage(4, Row{"text": "", "new_chat_title": "新的频道名"}),
			channelFixtureMessage(5, Row{"text": "该帖子已收录，消息将在5秒后自动删除！"}),
			channelFixtureMessage(6, Row{"text": "该帖子已收录，消息将在1秒后自动删除！"}),
			channelFixtureMessage(7, Row{"from": Row{"id": channelFixtureBotID}}),
			channelFixtureMessage(8, Row{"via_bot": Row{"id": channelFixtureBotID}}),
			channelFixtureMessage(10, Row{"text": channelRightsReadyNotice + "\n频道自动收录已开启，新帖子将自动收录。"}),
			channelFixtureMessage(11, Row{"text": channelRightsMessage("编辑消息")}),
		} {
			update(message, false)
		}
		update(channelFixtureMessage(9, Row{"edit_date": time.Now().Unix()}), true)
		if count("resources") != 0 || count("bot_channel_posts") != 0 {
			t.Fatal("ineligible or untracked edited posts were ingested")
		}
	})

	t.Run("Telegram media types and content are indexed without network requests", func(t *testing.T) {
		cases := []struct {
			id   int64
			kind string
			data Row
		}{
			{20, "article", Row{"text": "罕见星云专用词甲\n详细介绍"}},
			{21, "article", Row{"text": "", "caption": "图文说明", "photo": []Row{{"file_id": "photo"}}}},
			{22, "video", Row{"text": "", "caption": "视频说明", "video": Row{"file_id": "video"}}},
			{23, "audio", Row{"text": "", "caption": "音乐说明", "audio": Row{"file_id": "audio"}}},
			{24, "file", Row{"text": "", "caption": "文件说明", "document": Row{"file_id": "document"}}},
			{25, "article", Row{"text": "", "photo": []Row{{"file_id": "photo-only"}}}},
		}
		for _, tc := range cases {
			message := channelFixtureMessage(tc.id, tc.data)
			update(message, false)
			post := channelFixturePost(t, a, tc.id)
			resource, err := catalogRecord(a.DB, "resources", integer(post["resource_id"]), false)
			if err != nil || str(resource["type"]) != tc.kind || str(resource["status"]) != "published" ||
				str(resource["source"]) != "telegram_channel" || str(resource["title"]) == "" ||
				str(resource["url"]) != fmt.Sprintf("https://t.me/channel_fixture/%d", tc.id) ||
				str(post["notice_state"]) != "pending" {
				t.Fatalf("incorrect channel resource for message %d: resource=%v post=%v err=%v", tc.id, resource, post, err)
			}
			before := count("resources")
			channelFixtureUpdate(t, a, message, updateID, false)
			update(message, false)
			if count("resources") != before || count("bot_channel_posts") != before {
				t.Fatal("repeated update created another resource or notice")
			}
		}
		post := channelFixturePost(t, a, 20)
		assertCatalogKeywordResultIDs(t, searchCatalogKeywords(t, a, Row{"q": "罕见星云专用词甲"}), integer(post["resource_id"]))
	})

	t.Run("edits replace searchable content and retain manual fields", func(t *testing.T) {
		post := channelFixturePost(t, a, 20)
		resourceID := integer(post["resource_id"])
		categoryID, err := catalogInsert(a.DB, "categories", Row{"name": "人工分类", "created_at": now()})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = a.DB.Exec("UPDATE ts_resources SET tags='独特人工标签',category_id=? WHERE id=?", categoryID, resourceID); err != nil {
			t.Fatal(err)
		}
		if _, err = a.DB.Exec("UPDATE ts_bot_channel_posts SET notice_state='done',notice_message_id=9000 WHERE id=?", post["id"]); err != nil {
			t.Fatal(err)
		}
		edit := channelFixtureMessage(20, Row{"text": "全新海豚专用词乙", "edit_date": time.Now().Unix() + 10})
		update(edit, true)
		resource, err := catalogRecord(a.DB, "resources", resourceID, false)
		if err != nil || str(resource["title"]) != "全新海豚专用词乙" || str(resource["tags"]) != "独特人工标签" || integer(resource["category_id"]) != categoryID {
			t.Fatalf("edited post did not retain manual metadata: %v, %v", resource, err)
		}
		after := channelFixturePost(t, a, 20)
		if str(after["notice_state"]) != "done" || integer(after["notice_message_id"]) != 9000 {
			t.Fatal("editing restarted or replaced a notification")
		}
		assertCatalogKeywordResultIDs(t, searchCatalogKeywords(t, a, Row{"q": "全新海豚专用词乙"}), resourceID)
		assertCatalogKeywordResultIDs(t, searchCatalogKeywords(t, a, Row{"q": "罕见星云专用词甲"}))
		assertCatalogKeywordResultIDs(t, searchCatalogKeywords(t, a, Row{"q": "独特人工标签"}), resourceID)
		// Old edited content arriving with a newer update ID is still stale.
		update(channelFixtureMessage(20, Row{"text": "倒序内容不能覆盖", "edit_date": time.Now().Unix()}), true)
		resource, _ = catalogRecord(a.DB, "resources", resourceID, false)
		if str(resource["title"]) != "全新海豚专用词乙" {
			t.Fatal("stale edit overwrote the latest content")
		}
		// Even a nonstandard text on a known own message must not be indexed.
		before := count("resources")
		update(channelFixtureMessage(9000, Row{"text": "机器人自己的已登记提示"}), false)
		if count("resources") != before {
			t.Fatal("tracked receipt was reingested")
		}
	})

	t.Run("album fragments share one resource and one notification", func(t *testing.T) {
		before := count("resources")
		update(channelFixtureMessage(40, Row{"text": "", "media_group_id": "123456789", "photo": []Row{{"file_id": "one"}}}), false)
		update(channelFixtureMessage(41, Row{"text": "", "media_group_id": "123456789", "caption": "完整相册介绍", "video": Row{"file_id": "two"}}), false)
		update(channelFixtureMessage(42, Row{"text": "", "media_group_id": "123456789", "photo": []Row{{"file_id": "three"}}}), false)
		post := channelFixturePost(t, a, 40)
		resource, err := catalogRecord(a.DB, "resources", integer(post["resource_id"]), false)
		if err != nil || count("resources") != before+1 || str(resource["description"]) != "完整相册介绍" ||
			str(resource["type"]) != "video" || str(resource["url"]) != "https://t.me/channel_fixture/40" ||
			str(post["post_key"]) != "album:123456789" {
			t.Fatalf("album aggregation failed: %v %v %v", post, resource, err)
		}
	})

	t.Run("moderation and prior submissions cannot be bypassed", func(t *testing.T) {
		user := commerceTestUser(t, a)
		for i, status := range []string{"pending", "rejected"} {
			messageID := int64(50 + i)
			link := fmt.Sprintf("https://t.me/channel_fixture/%d", messageID)
			_, err := catalogInsert(a.DB, "submissions", Row{
				"user_id": user, "title": "已存在审核", "url": link, "url_hash": hash(link),
				"type": "article", "description": "", "status": status, "created_at": now(),
			})
			if err != nil {
				t.Fatal(err)
			}
			update(channelFixtureMessage(messageID, nil), false)
			post := channelFixturePost(t, a, messageID)
			if str(post["notice_state"]) != "skipped" || integer(post["resource_id"]) != 0 {
				t.Fatal("prior submission was automatically approved", post)
			}
		}
		link := "https://t.me/channel_fixture/52"
		blockedID := seedCatalogKeywordResource(t, a, Row{"url": link, "url_hash": hash(link), "title": "已封禁记录", "status": "blocked"}, true)
		update(channelFixtureMessage(52, nil), false)
		blocked, _ := catalogRecord(a.DB, "resources", blockedID, false)
		if str(blocked["status"]) != "blocked" || str(blocked["title"]) != "已封禁记录" || str(channelFixturePost(t, a, 52)["notice_state"]) != "skipped" {
			t.Fatal("a blocked preexisting URL was overwritten")
		}
		post := channelFixturePost(t, a, 21)
		if _, err := a.DB.Exec("UPDATE ts_resources SET status='hidden' WHERE id=?", post["resource_id"]); err != nil {
			t.Fatal(err)
		}
		update(channelFixtureMessage(21, Row{"text": "不要重新发布", "edit_date": time.Now().Unix()}), true)
		hidden, _ := catalogRecord(a.DB, "resources", integer(post["resource_id"]), false)
		if str(hidden["status"]) != "hidden" || str(hidden["title"]) != "图文说明" {
			t.Fatal("an edit revived or changed a hidden resource")
		}
		deleted := channelFixturePost(t, a, 22)
		if _, err := a.DB.Exec("DELETE FROM ts_resources WHERE id=?", deleted["resource_id"]); err != nil {
			t.Fatal(err)
		}
		before := count("resources")
		update(channelFixtureMessage(22, Row{"text": "不要恢复已删除记录", "edit_date": time.Now().Unix()}), true)
		if count("resources") != before {
			t.Fatal("an edit recreated a deleted resource")
		}
	})
}

func TestChannelConfigureMySQL(t *testing.T) {
	a := newCatalogKeywordSearchFixture(t)
	chat := Row{"id": channelFixtureChatID, "type": "channel", "username": "Channel_Fixture", "title": "配置夹具"}
	member := Row{"status": "member"}
	calls := []string{}
	a.TelegramCall = func(_ context.Context, method string, params Row) (Row, error) {
		calls = append(calls, method)
		switch method {
		case "getMe":
			return Row{"id": channelFixtureBotID}, nil
		case "getChat":
			return chat, nil
		case "getChatMember":
			if integer(params["chat_id"]) != channelFixtureChatID || integer(params["user_id"]) != channelFixtureBotID {
				t.Fatal("permission lookup used the wrong identity")
			}
			return member, nil
		default:
			return nil, fmt.Errorf("unexpected Telegram method %s", method)
		}
	}
	ctx := context.Background()
	if _, err := a.ConfigureChannelIngestion(ctx, "https://example.com/fixture", true); err == nil || len(calls) != 0 {
		t.Fatal("invalid configuration reached Telegram")
	}
	if _, err := a.ConfigureChannelIngestion(ctx, "@channel_fixture", true); err == nil || !strings.Contains(err.Error(), "管理员") {
		t.Fatal("non-admin bot was enabled", err)
	}
	member = Row{"status": "administrator", "can_post_messages": false}
	if _, err := a.ConfigureChannelIngestion(ctx, "@channel_fixture", true); err == nil {
		t.Fatal("bot without posting permission was enabled")
	}
	member["can_post_messages"] = true
	if _, err := a.ConfigureChannelIngestion(ctx, "@channel_fixture", true); err == nil || !strings.Contains(err.Error(), "编辑消息") {
		t.Fatal("bot without editing permission was enabled", err)
	}
	member["can_edit_messages"] = true
	result, err := a.ConfigureChannelIngestion(ctx, "https://t.me/Channel_Fixture", true)
	if err != nil || integer(result["chat_id"]) != channelFixtureChatID || !boolean(result["enabled"]) {
		t.Fatal("authorized channel was not enabled", result, err)
	}
	row, err := one(a.DB, "SELECT * FROM ts_bot_channels WHERE bot_id=? AND chat_id=?", channelFixtureBotID, channelFixtureChatID)
	if err != nil || str(row["username"]) != "channel_fixture" || !boolean(row["enabled"]) || !boolean(row["ingestion_ready"]) {
		t.Fatal("channel identity was not persisted", row, err)
	}
	chat = Row{"id": channelFixtureChatID, "type": "channel", "title": "私人频道"}
	if _, err := a.ConfigureChannelIngestion(ctx, "@channel_fixture", true); err == nil {
		t.Fatal("private channel was enabled")
	}
	chat = Row{"id": channelFixtureChatID, "type": "channel", "username": "channel_fixture", "title": "配置夹具"}
	before := len(calls)
	if _, err := a.ConfigureChannelIngestion(ctx, "@channel_fixture", false); err != nil {
		t.Fatal(err)
	}
	if len(calls)-before != 2 {
		t.Fatal("disabling a channel should not require admin permissions")
	}
	row, _ = one(a.DB, "SELECT enabled FROM ts_bot_channels WHERE bot_id=? AND chat_id=?", channelFixtureBotID, channelFixtureChatID)
	if boolean(row["enabled"]) {
		t.Fatal("channel did not disable")
	}
}

func TestChannelProcessUpdateAndMigrationMySQL(t *testing.T) {
	a := channelFixtureApp(t)
	ctx := context.Background()
	bot := Row{"id": channelFixtureBotID}
	update := Row{"update_id": int64(900001), "channel_post": channelFixtureMessage(234, Row{"text": "正式更新处理入口夹具"})}
	if err := a.processBotUpdate(ctx, update, bot); err != nil {
		t.Fatal(err)
	}
	post := channelFixturePost(t, a, 234)
	first, err := one(a.DB, "SELECT state,completed_at FROM ts_bot_updates WHERE bot_id=? AND update_id=?", channelFixtureBotID, update["update_id"])
	if err != nil || str(first["state"]) != "done" || first["completed_at"] == nil {
		t.Fatalf("channel update was not completed: %v, %v", first, err)
	}
	// A repeated terminal update must not re-enter ingestion even if its body
	// differs. This models worker replay after saving the completion marker.
	update["channel_post"] = channelFixtureMessage(234, Row{"text": "重复投递不应覆盖"})
	if err := a.processBotUpdate(ctx, update, bot); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"resources", "bot_channel_posts", "bot_updates"} {
		count, err := cCount(a.DB, "SELECT COUNT(*) FROM ts_"+table)
		if err != nil || count != 1 {
			t.Fatalf("replayed channel update duplicated %s: %d, %v", table, count, err)
		}
	}
	resource, err := catalogRecord(a.DB, "resources", integer(post["resource_id"]), false)
	if err != nil || str(resource["title"]) != "正式更新处理入口夹具" || str(post["notice_state"]) != "pending" {
		t.Fatalf("worker replay changed the original resource: %v, %v", resource, err)
	}

	// Repeated database upgrades must preserve operator choices and pending
	// cleanup IDs/deadlines instead of reseeding or losing their business rows.
	if _, err := a.DB.Exec("UPDATE ts_bot_channels SET enabled=0,last_error='fixture operator state' WHERE bot_id=? AND chat_id=?", channelFixtureBotID, channelFixtureChatID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.DB.Exec("UPDATE ts_bot_channel_posts SET notice_state='countdown',notice_message_id=902,notice_delete_at=? WHERE id=?", time.Now().UnixMilli()+5000, post["id"]); err != nil {
		t.Fatal(err)
	}
	channelBefore, _ := one(a.DB, "SELECT * FROM ts_bot_channels WHERE bot_id=? AND chat_id=?", channelFixtureBotID, channelFixtureChatID)
	postBefore := channelFixturePost(t, a, 234)
	for range 2 {
		if err := a.migrate(ctx, false); err != nil {
			t.Fatal(err)
		}
	}
	channelAfter, _ := one(a.DB, "SELECT * FROM ts_bot_channels WHERE bot_id=? AND chat_id=?", channelFixtureBotID, channelFixtureChatID)
	postAfter := channelFixturePost(t, a, 234)
	if encode(channelAfter) != encode(channelBefore) || encode(postAfter) != encode(postBefore) {
		t.Fatal("repeated migration changed channel configuration or a pending notice")
	}
}
