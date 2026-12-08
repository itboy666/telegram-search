package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

type chatUpdateFixture struct {
	a                          *App
	bot, chat, from, metadata  Row
	resourceID, nextMessage    int64
	role                       string
	calls                      []Row
	onGetChat, onGetSelfMember func()
}

func newChatUpdateFixture(t *testing.T, kind string) *chatUpdateFixture {
	t.Helper()
	a := newCatalogKeywordSearchFixture(t)
	f := &chatUpdateFixture{
		a: a, bot: Row{"id": channelFixtureBotID, "username": "queue_fixture_bot"},
		chat: Row{"id": channelFixtureChatID, "type": kind, "title": "旧名称", "username": "chat_update_fixture"},
		from: Row{"id": int64(9911223344), "first_name": "Fixture admin"},
		role: "administrator", nextMessage: 900,
	}
	f.metadata = catalogMerge(f.chat, Row{"title": "监听技术交流群 #技术", "description": "新的资源说明 #云端 #中文"})
	resourceKind := "group"
	if kind == "channel" {
		resourceKind = "channel"
		if _, err := a.DB.Exec(`INSERT INTO ts_bot_channels
			(bot_id,chat_id,username,title,enabled,status,ingestion_ready,rights_checked_at,created_at,updated_at)
			VALUES(?,?,?,'旧名称',1,'administrator',1,?,?,?)`,
			f.bot["id"], f.chat["id"], f.chat["username"], time.Now().Unix(), now(), now()); err != nil {
			t.Fatal(err)
		}
	} else {
		if _, err := a.rememberSecurityGroup(integer(f.bot["id"]), f.chat, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := a.saveGroupSearchPermissions(integer(f.bot["id"]), f.chat, fullGroupBotMember(f.bot, "administrator")); err != nil {
			t.Fatal(err)
		}
	}
	link := "https://t.me/" + str(f.chat["username"])
	f.resourceID = seedCatalogKeywordResource(t, a, Row{
		"title": "旧名称", "description": "旧简介", "members": int64(3), "tags": "人工标签",
		"type": resourceKind, "url": link, "url_hash": hash(link),
	}, true)
	a.TelegramCall = func(_ context.Context, method string, params Row) (Row, error) {
		f.calls = append(f.calls, Row{"method": method, "params": decode(encode(params))})
		if integer(params["chat_id"]) != integer(f.chat["id"]) {
			return nil, fmt.Errorf("wrong Telegram chat: %s", method)
		}
		switch method {
		case "getChat":
			if f.onGetChat != nil {
				f.onGetChat()
			}
			return f.metadata, nil
		case "getChatMember":
			if integer(params["user_id"]) == integer(f.bot["id"]) {
				if f.onGetSelfMember != nil {
					f.onGetSelfMember()
				}
				if kind == "channel" {
					return channelRightsFixtureMember(), nil
				}
				return fullGroupBotMember(f.bot, "administrator"), nil
			}
			return Row{"status": f.role}, nil
		case "getChatMemberCount":
			return Row{"ok": int64(321)}, nil
		case "sendMessage":
			f.nextMessage++
			return Row{"message_id": f.nextMessage}, nil
		default:
			return nil, fmt.Errorf("unexpected Telegram method %s", method)
		}
	}
	return f
}

func (f *chatUpdateFixture) message() Row {
	message := Row{"message_id": int64(123), "date": time.Now().Unix(), "chat": f.chat, "text": "/update"}
	if str(f.chat["type"]) == "channel" {
		message["sender_chat"] = f.chat
	} else {
		message["from"] = f.from
	}
	return message
}

func (f *chatUpdateFixture) update(t *testing.T, message Row, edited bool) {
	t.Helper()
	field := "message"
	if str(f.chat["type"]) == "channel" {
		field = "channel_post"
	}
	if edited {
		field = "edited_" + field
	}
	if err := f.a.handleUpdate(context.Background(), Row{"update_id": int64(1234), field: message}, f.bot); err != nil {
		t.Fatal(err)
	}
}

func (f *chatUpdateFixture) claim(t *testing.T) Row {
	t.Helper()
	if _, err := f.a.DB.Exec("UPDATE ts_bot_chat_refresh_jobs SET not_before=0 WHERE bot_id=?", f.bot["id"]); err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.DB.Exec("UPDATE ts_bot_chat_refresh_gates SET next_action_at=0 WHERE bot_id=?", f.bot["id"]); err != nil {
		t.Fatal(err)
	}
	job, err := f.a.claimChatMetadataRefresh(context.Background(), integer(f.bot["id"]))
	if err != nil || job == nil {
		t.Fatal("queued refresh not claimable", job, err)
	}
	return job
}

func TestBotChatUpdateEnqueuesAndRefreshesMySQL(t *testing.T) {
	for _, kind := range []string{"supergroup", "channel"} {
		t.Run(kind, func(t *testing.T) {
			f := newChatUpdateFixture(t, kind)
			start := time.Now().UnixMilli()
			f.update(t, f.message(), false)
			for _, call := range f.calls {
				if str(call["method"]) == "getChat" || str(call["method"]) == "getChatMemberCount" {
					t.Fatal("command synchronously fetched metadata", f.calls)
				}
			}
			jobCount, err := cCount(f.a.DB, "SELECT COUNT(*) FROM ts_bot_chat_refresh_jobs")
			if err != nil || jobCount != 1 {
				t.Fatal("command did not enqueue exactly one refresh", jobCount, err)
			}
			cleanup, err := one(f.a.DB, "SELECT * FROM ts_bot_transient_messages WHERE bot_id=?", f.bot["id"])
			if err != nil || cleanup == nil || integer(cleanup["source_message_id"]) != 123 ||
				integer(cleanup["message_id"]) != 901 || integer(cleanup["due_at"]) < start+10000 {
				t.Fatal("acknowledgement was not scheduled for ten-second cleanup", cleanup, err)
			}
			if posts, err := cCount(f.a.DB, "SELECT COUNT(*) FROM ts_bot_channel_posts"); err != nil || posts != 0 {
				t.Fatal("channel command was indexed as a post", posts, err)
			}
			before, err := catalogRecord(f.a.DB, "resources", f.resourceID, false)
			if err != nil || str(before["title"]) != "旧名称" {
				t.Fatal("queued command changed metadata before worker execution", before, err)
			}
			job := f.claim(t)
			result, err := f.a.refreshTelegramChatMetadata(context.Background(), job)
			if err != nil || integer(result["resource_id"]) != f.resourceID {
				t.Fatal("background refresh failed", result, err)
			}
			if err := f.a.finishChatMetadataRefresh(context.Background(), job, result, nil); err != nil {
				t.Fatal(err)
			}
			resource, err := catalogRecord(f.a.DB, "resources", f.resourceID, false)
			if err != nil || str(resource["title"]) != "监听技术交流群 #技术" || integer(resource["members"]) != 321 ||
				str(resource["description"]) != str(f.metadata["description"]) || !strings.Contains(str(resource["tags"]), "人工标签") ||
				!strings.Contains(str(resource["tags"]), "云端") || !strings.Contains(str(resource["tags"]), "技术") {
				t.Fatal("authoritative metadata or manual tags were lost", resource, err)
			}
			assertCatalogKeywordResultIDs(t, searchCatalogKeywords(t, f.a, Row{"q": "监听"}), f.resourceID)
			assertCatalogKeywordResultIDs(t, searchCatalogKeywords(t, f.a, Row{"q": "云端"}), f.resourceID)
			if count, err := cCount(f.a.DB, "SELECT COUNT(*) FROM ts_resources"); err != nil || count != 1 {
				t.Fatal("refresh created a duplicate resource", count, err)
			}
		})
	}
}

func TestBotChatUpdateRejectsUnauthorizedAndForwardedCommandsMySQL(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		role       string
		extra      Row
		edited     bool
	}{
		{"member", "supergroup", "member", nil, false},
		{"anonymous", "supergroup", "administrator", Row{"sender_chat": Row{"id": channelFixtureChatID, "type": "supergroup"}}, false},
		{"edited", "supergroup", "administrator", nil, true},
		{"group_forward", "supergroup", "administrator", Row{"forward_origin": Row{"type": "user", "date": time.Now().Unix()}}, false},
		{"other_bot", "supergroup", "administrator", Row{"text": "/update@another_fixture_bot"}, false},
		{"channel_forward", "channel", "administrator", Row{"forward_origin": Row{"type": "channel", "date": time.Now().Unix()}}, false},
		{"channel_edit", "channel", "administrator", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newChatUpdateFixture(t, tc.kind)
			f.role = tc.role
			f.update(t, catalogMerge(f.message(), tc.extra), tc.edited)
			count, err := cCount(f.a.DB, "SELECT COUNT(*) FROM ts_bot_chat_refresh_jobs")
			if err != nil || count != 0 {
				t.Fatal("untrusted or edited command enqueued a refresh", count, err)
			}
			for _, call := range f.calls {
				if str(call["method"]) == "getChat" || str(call["method"]) == "getChatMemberCount" {
					t.Fatal("rejected command fetched metadata", f.calls)
				}
			}
		})
	}
}

func TestBotChatRefreshRejectsConcurrentEditsAndRevocationsMySQL(t *testing.T) {
	for _, tc := range []struct {
		name, kind, mutation string
	}{
		{"changed_url", "supergroup", "url"},
		{"hidden_resource", "channel", "hidden"},
		{"group_rights_revoked", "supergroup", "rights"},
		{"channel_rights_revoked", "channel", "rights"},
		{"old_lease", "supergroup", "lease"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newChatUpdateFixture(t, tc.kind)
			f.update(t, f.message(), false)
			job := f.claim(t)
			switch tc.mutation {
			case "url":
				f.onGetChat = func() {
					link := "https://t.me/manual_editor_change"
					if _, err := f.a.DB.Exec("UPDATE ts_resources SET url=?,url_hash=? WHERE id=?", link, hash(link), f.resourceID); err != nil {
						t.Error(err)
					}
				}
			case "hidden":
				f.onGetChat = func() {
					if _, err := f.a.DB.Exec("UPDATE ts_resources SET status='hidden' WHERE id=?", f.resourceID); err != nil {
						t.Error(err)
					}
				}
			case "rights":
				f.onGetSelfMember = func() {
					table, ready := "ts_bot_groups", "search_ready"
					if tc.kind == "channel" {
						table, ready = "ts_bot_channels", "ingestion_ready"
					}
					if _, err := f.a.DB.Exec("UPDATE "+table+" SET "+ready+"=0,missing_rights='撤权夹具' WHERE bot_id=? AND chat_id=?", f.bot["id"], f.chat["id"]); err != nil {
						t.Error(err)
					}
				}
			case "lease":
				if _, err := f.a.DB.Exec("UPDATE ts_bot_chat_refresh_jobs SET lease_token=? WHERE id=?", randomHex(16), job["id"]); err != nil {
					t.Fatal(err)
				}
			}
			_, err := f.a.refreshTelegramChatMetadata(context.Background(), job)
			if err == nil {
				t.Fatal("concurrent resource edit, revocation or stale lease was ignored")
			}
			if tc.mutation == "lease" && !errors.Is(err, errChatMetadataRefreshLeaseLost) {
				t.Fatal("stale lease returned an unrelated error", err)
			}
			resource, err := catalogRecord(f.a.DB, "resources", f.resourceID, false)
			if err != nil || str(resource["title"]) != "旧名称" || integer(resource["members"]) != 3 {
				t.Fatal("failed refresh changed resource metadata", resource, err)
			}
			if tc.mutation == "rights" {
				table, ready := "ts_bot_groups", "search_ready"
				if tc.kind == "channel" {
					table, ready = "ts_bot_channels", "ingestion_ready"
				}
				row, err := one(f.a.DB, "SELECT "+ready+" FROM "+table+" WHERE bot_id=? AND chat_id=?", f.bot["id"], f.chat["id"])
				if err != nil || boolean(row[ready]) {
					t.Fatal("stale Telegram response restored revoked permissions", row, err)
				}
			}
		})
	}
}
