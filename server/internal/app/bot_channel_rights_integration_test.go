package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func channelRightsFixtureMember() Row {
	return Row{
		"status": "administrator", "user": Row{"id": channelFixtureBotID, "is_bot": true},
		"can_post_messages": true, "can_edit_messages": true,
	}
}

func channelRightsFixtureExpire(t *testing.T, a *App) {
	t.Helper()
	if _, err := a.DB.Exec("UPDATE ts_bot_channels SET rights_checked_at=? WHERE bot_id=? AND chat_id=?",
		time.Now().Unix()-61, channelFixtureBotID, channelFixtureChatID); err != nil {
		t.Fatal(err)
	}
}

func channelRightsFixtureCount(t *testing.T, a *App, table string) int64 {
	t.Helper()
	if table != "resources" && table != "bot_channel_posts" && table != "bot_channels" {
		t.Fatal("unsupported fixture table")
	}
	count, err := cCount(a.DB, "SELECT COUNT(*) FROM ts_"+table)
	if err != nil {
		t.Fatal(err)
	}
	return count
}

func TestChannelRequiredRightsGateMySQL(t *testing.T) {
	for _, missing := range []string{"can_post_messages", "can_edit_messages", "administrator"} {
		t.Run(missing, func(t *testing.T) {
			a := channelFixtureApp(t)
			channelRightsFixtureExpire(t, a)
			member := channelRightsFixtureMember()
			if missing == "administrator" {
				member["status"] = "member"
			} else {
				member[missing] = false
			}
			lookups := 0
			a.TelegramCall = func(_ context.Context, method string, params Row) (Row, error) {
				if method != "getChatMember" || integer(params["chat_id"]) != channelFixtureChatID ||
					integer(params["user_id"]) != channelFixtureBotID {
					return nil, fmt.Errorf("unexpected permission request %s", method)
				}
				lookups++
				return member, nil
			}
			channelFixtureUpdate(t, a, channelFixtureMessage(11, nil), 101, false)
			if channelRightsFixtureCount(t, a, "resources") != 0 || channelRightsFixtureCount(t, a, "bot_channel_posts") != 0 {
				t.Fatal("a channel without all required rights was ingested")
			}
			row, err := one(a.DB, "SELECT * FROM ts_bot_channels WHERE bot_id=? AND chat_id=?", channelFixtureBotID, channelFixtureChatID)
			if err != nil || row == nil || boolean(row["ingestion_ready"]) || str(row["missing_rights"]) == "" || !boolean(row["enabled"]) {
				t.Fatalf("permission refusal must preserve the operator setting and record missing rights: %v %v", row, err)
			}
			channelFixtureUpdate(t, a, channelFixtureMessage(12, nil), 102, false)
			if lookups != 1 {
				t.Fatalf("negative permission cache was not respected: %d lookups", lookups)
			}
		})
	}
}

func TestChannelMembershipRightsChangesMySQL(t *testing.T) {
	a := channelFixtureApp(t)
	full := channelRightsFixtureMember()
	noEdit := catalogMerge(full, Row{"can_edit_messages": false})
	chat := object(channelFixtureMessage(1, nil)["chat"])
	a.TelegramCall = func(_ context.Context, method string, params Row) (Row, error) {
		if method == "sendMessage" {
			return Row{"message_id": int64(901)}, nil
		}
		return nil, fmt.Errorf("membership event must update permissions without lookup: %s", method)
	}
	membership := func(old, member Row, updateID int64) {
		t.Helper()
		err := a.handleUpdate(context.Background(), Row{
			"update_id": updateID,
			"my_chat_member": Row{
				"chat": chat, "from": Row{"id": int64(9922334455)}, "date": time.Now().Unix(),
				"old_chat_member": old, "new_chat_member": member,
			},
		}, Row{"id": channelFixtureBotID})
		if err != nil {
			t.Fatal(err)
		}
	}
	channelFixtureUpdate(t, a, channelFixtureMessage(20, nil), 200, false)
	if channelRightsFixtureCount(t, a, "resources") != 1 {
		t.Fatal("fully authorized fixture did not ingest")
	}
	membership(full, noEdit, 201)
	channelFixtureUpdate(t, a, channelFixtureMessage(21, nil), 202, false)
	if channelRightsFixtureCount(t, a, "resources") != 1 {
		t.Fatal("a fresh positive cache overrode permission revocation")
	}
	membership(noEdit, full, 203)
	channelFixtureUpdate(t, a, channelFixtureMessage(22, nil), 204, false)
	if channelRightsFixtureCount(t, a, "resources") != 2 {
		t.Fatal("restored rights did not resume ingestion")
	}
	left := Row{"status": "kicked", "user": Row{"id": channelFixtureBotID, "is_bot": true}}
	membership(full, left, 205)
	channelFixtureUpdate(t, a, channelFixtureMessage(23, nil), 206, false)
	row, err := one(a.DB, "SELECT * FROM ts_bot_channels WHERE bot_id=? AND chat_id=?", channelFixtureBotID, channelFixtureChatID)
	if err != nil || channelRightsFixtureCount(t, a, "resources") != 2 ||
		str(row["status"]) != "kicked" || boolean(row["ingestion_ready"]) || !boolean(row["enabled"]) {
		t.Fatalf("removed bot remained authorized or changed operator opt-in: %v %v", row, err)
	}
}

func TestChannelPermissionScopeAndLookupFailureMySQL(t *testing.T) {
	a := channelFixtureApp(t)
	ctx := context.Background()
	calls := 0
	a.TelegramCall = func(_ context.Context, method string, _ Row) (Row, error) {
		if method == "sendMessage" {
			return Row{"message_id": int64(901)}, nil
		}
		if method != "getChatMember" {
			return nil, fmt.Errorf("unexpected Telegram request %s", method)
		}
		calls++
		return nil, errors.New("fixture permission service unavailable")
	}
	unknown := Row{"id": channelFixtureChatID - 1, "type": "channel", "username": "unknown_fixture"}
	if ready, err := a.channelIngestionPermissions(ctx, channelFixtureBotID, unknown); err != nil || ready || calls != 0 {
		t.Fatalf("unconfigured channel reached Telegram or became ready: %t %v %d", ready, err, calls)
	}
	if _, err := a.DB.Exec("UPDATE ts_bot_channels SET enabled=0 WHERE bot_id=? AND chat_id=?", channelFixtureBotID, channelFixtureChatID); err != nil {
		t.Fatal(err)
	}
	chat := object(channelFixtureMessage(1, nil)["chat"])
	if ready, err := a.channelIngestionPermissions(ctx, channelFixtureBotID, chat); err != nil || ready || calls != 0 {
		t.Fatalf("disabled channel reached Telegram or became ready: %t %v %d", ready, err, calls)
	}
	// Neither joining a new public/private channel nor restoring permissions in
	// an explicitly disabled source is permission to publish its contents.
	for _, target := range []Row{
		unknown,
		{"id": channelFixtureChatID - 2, "type": "channel", "title": "私人频道"},
		chat,
	} {
		if err := a.ChannelMembership(ctx, Row{
			"chat": target, "from": Row{"id": int64(9922334455)},
			"old_chat_member": Row{"status": "left"},
			"new_chat_member": channelRightsFixtureMember(),
		}, channelFixtureBotID); err != nil {
			t.Fatal(err)
		}
	}
	if channelRightsFixtureCount(t, a, "bot_channels") != 1 {
		t.Fatal("a membership update automatically configured a source")
	}
	row, err := one(a.DB, "SELECT enabled FROM ts_bot_channels WHERE bot_id=? AND chat_id=?", channelFixtureBotID, channelFixtureChatID)
	if err != nil || boolean(row["enabled"]) {
		t.Fatal("membership update automatically enabled a source", err)
	}
	channelFixtureUpdate(t, a, channelFixtureMessage(30, nil), 300, false)
	channelFixtureUpdate(t, a, channelFixtureMessage(31, Row{"chat": Row{
		"id": channelFixtureChatID - 2, "type": "channel", "title": "私人频道",
	}}), 301, false)
	if channelRightsFixtureCount(t, a, "resources") != 0 {
		t.Fatal("a private or disabled source was ingested")
	}
	if _, err := a.DB.Exec("UPDATE ts_bot_channels SET enabled=1 WHERE bot_id=? AND chat_id=?", channelFixtureBotID, channelFixtureChatID); err != nil {
		t.Fatal(err)
	}
	channelRightsFixtureExpire(t, a)
	// Ignore any welcome attempts from membership tests when assessing refresh.
	calls = 0
	channelFixtureUpdate(t, a, channelFixtureMessage(32, nil), 302, false)
	row, err = one(a.DB, "SELECT ingestion_ready,missing_rights FROM ts_bot_channels WHERE bot_id=? AND chat_id=?", channelFixtureBotID, channelFixtureChatID)
	if err != nil || calls != 1 || boolean(row["ingestion_ready"]) || str(row["missing_rights"]) == "" ||
		channelRightsFixtureCount(t, a, "resources") != 0 {
		t.Fatalf("lookup failure did not fail closed: %v %v calls=%d", row, err, calls)
	}
}

func TestChannelRightsCacheRefreshMySQL(t *testing.T) {
	a := channelFixtureApp(t)
	chat := object(channelFixtureMessage(1, nil)["chat"])
	lookups := 0
	a.TelegramCall = func(_ context.Context, method string, _ Row) (Row, error) {
		if method != "getChatMember" {
			return nil, fmt.Errorf("unexpected Telegram request %s", method)
		}
		lookups++
		return channelRightsFixtureMember(), nil
	}
	channelRightsFixtureExpire(t, a)
	for range 2 {
		if ready, err := a.channelIngestionPermissions(context.Background(), channelFixtureBotID, chat); err != nil || !ready {
			t.Fatalf("valid permissions did not become ready: %t %v", ready, err)
		}
	}
	if lookups != 1 {
		t.Fatalf("fresh permissions were not cached: %d", lookups)
	}
	channelRightsFixtureExpire(t, a)
	if ready, err := a.channelIngestionPermissions(context.Background(), channelFixtureBotID, chat); err != nil || !ready || lookups != 2 {
		t.Fatalf("expired permissions did not refresh: %t %v lookups=%d", ready, err, lookups)
	}
}

func TestChannelRightsRevocationNoticeCleanupMySQL(t *testing.T) {
	a, post := channelNoticeDatabaseFixture(t)
	ctx := context.Background()
	calls := []Row{}
	a.TelegramCall = func(_ context.Context, method string, params Row) (Row, error) {
		calls = append(calls, Row{"method": method, "params": params})
		if method != "deleteMessage" || integer(params["message_id"]) != 901 ||
			integer(params["chat_id"]) != channelFixtureChatID {
			return nil, fmt.Errorf("revoked channel attempted an unexpected operation: %s", method)
		}
		return Row{"ok": true}, nil
	}
	noPost := catalogMerge(channelRightsFixtureMember(), Row{"can_post_messages": false})
	if err := a.ChannelMembership(ctx, Row{
		"chat":            object(channelFixtureMessage(1, nil)["chat"]),
		"old_chat_member": channelRightsFixtureMember(),
		"new_chat_member": noPost,
	}, channelFixtureBotID); err != nil {
		t.Fatal(err)
	}
	channelNoticeFixtureReady(t, a, post, nil)
	channelNoticeFixtureOnce(t, a)
	after := channelFixturePost(t, a, 123)
	if len(calls) != 0 || str(after["notice_state"]) != "skipped" {
		t.Fatalf("revoked rights still allowed a pending success notification: %v calls=%v", after, calls)
	}
	// Losing readiness must not strand a notice sent before the revocation.
	// Cleanup may try deleting that known bot message, never the source post.
	channelNoticeFixtureReady(t, a, post, Row{
		"notice_state": "countdown", "notice_message_id": 901,
		"notice_delete_at": time.Now().UnixMilli() - 1,
	})
	channelNoticeFixtureOnce(t, a)
	after = channelFixturePost(t, a, 123)
	if len(calls) != 1 || str(object(calls[0]["params"])["message_id"]) != "901" || str(after["notice_state"]) != "done" {
		t.Fatalf("permission revocation blocked safe cleanup or targeted the original post: %v calls=%v", after, calls)
	}
}

func TestChannelRightsMigrationPreservesOptInMySQL(t *testing.T) {
	a := channelFixtureApp(t)
	ctx := context.Background()
	if _, err := a.DB.Exec("UPDATE ts_bot_channels SET enabled=0 WHERE bot_id=? AND chat_id=?", channelFixtureBotID, channelFixtureChatID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.DB.Exec("DELETE FROM ts_schema_migrations WHERE version='020_channel_admin_rights'"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.DB.Exec(`ALTER TABLE ts_bot_channels
		DROP COLUMN status,DROP COLUMN ingestion_ready,DROP COLUMN rights_checked_at,DROP COLUMN missing_rights`); err != nil {
		t.Fatal(err)
	}
	status, err := readDatabaseUpgradeStatus(ctx, a.DB)
	if err != nil || status.UpToDate || !strings.Contains(strings.Join(status.PendingVersions, ","), "020_channel_admin_rights") {
		t.Fatalf("old schema did not report pending rights upgrade: %v %v", status, err)
	}
	if err := a.migrate(ctx, false); err != nil {
		t.Fatal(err)
	}
	row, err := one(a.DB, "SELECT * FROM ts_bot_channels WHERE bot_id=? AND chat_id=?", channelFixtureBotID, channelFixtureChatID)
	if err != nil || boolean(row["enabled"]) || boolean(row["ingestion_ready"]) || integer(row["rights_checked_at"]) != 0 {
		t.Fatalf("migration altered opt-in or trusted unchecked permissions: %v %v", row, err)
	}
	if _, err := a.DB.Exec(`UPDATE ts_bot_channels SET status='administrator',ingestion_ready=0,
		rights_checked_at=12345,missing_rights='缺少编辑权限' WHERE bot_id=? AND chat_id=?`, channelFixtureBotID, channelFixtureChatID); err != nil {
		t.Fatal(err)
	}
	before, err := one(a.DB, "SELECT * FROM ts_bot_channels WHERE bot_id=? AND chat_id=?", channelFixtureBotID, channelFixtureChatID)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := a.migrate(ctx, false); err != nil {
			t.Fatal(err)
		}
	}
	after, err := one(a.DB, "SELECT * FROM ts_bot_channels WHERE bot_id=? AND chat_id=?", channelFixtureBotID, channelFixtureChatID)
	if err != nil || encode(after) != encode(before) {
		t.Fatalf("repeated migration reset permission diagnostics or operator opt-in: %v %v", after, err)
	}
}
