package app

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestBotDefaultAdministratorRightsMatchChatCapabilities(t *testing.T) {
	group := botDefaultAdministratorRights(false)
	if boolean(group["can_send_welcome_messages"]) {
		t.Fatal("default rights request the unrelated native welcome feature")
	}
	for _, key := range []string{"can_delete_messages", "can_restrict_members", "can_pin_messages"} {
		if !boolean(group[key]) {
			t.Fatalf("group invitation must request the moderation right %s", key)
		}
	}
	for key, value := range group {
		// Telegram implies basic chat-management access whenever one of the
		// scoped admin rights is active; no additional management scopes are
		// requested.
		if boolean(value) && key != "can_manage_chat" && key != "can_delete_messages" && key != "can_restrict_members" && key != "can_pin_messages" {
			t.Fatalf("group invitation requests an unnecessary permission %s", key)
		}
	}
	// The three moderation rights satisfy the admission check for groups,
	// supergroups, and forum-enabled supergroups.
	for _, chat := range []Row{{"type": "group"}, {"type": "supergroup", "is_forum": true}} {
		member := catalogMerge(group, Row{"status": "administrator"})
		if missing := groupAdminMissingRights(chat, member); len(missing) != 0 {
			t.Fatalf("group invitation omits required permissions: %v", missing)
		}
	}
	for _, key := range []string{"can_post_messages", "can_edit_messages", "can_manage_direct_messages", "can_send_messages"} {
		if _, exists := group[key]; exists {
			t.Fatalf("group invitation contains inapplicable permission %s", key)
		}
	}
	channel := botDefaultAdministratorRights(true)
	if !boolean(channel["can_post_messages"]) || !boolean(channel["can_edit_messages"]) {
		t.Fatal("channel invitation must request both posting and editing messages")
	}
	for key, value := range channel {
		if _, ok := value.(bool); !ok {
			t.Fatalf("administrator permission %s is not a Boolean", key)
		}
		if key != "can_manage_chat" && key != "can_post_messages" && key != "can_edit_messages" && boolean(value) {
			t.Fatalf("channel invitation requests unnecessary permission %s", key)
		}
	}
	for _, key := range []string{"can_pin_messages", "can_manage_topics", "can_manage_tags", "can_send_messages"} {
		if _, exists := channel[key]; exists {
			t.Fatalf("channel invitation contains inapplicable permission %s", key)
		}
	}
	if boolean(group["is_anonymous"]) || boolean(channel["is_anonymous"]) {
		t.Fatal("bot invitation must not request anonymous administrator identity")
	}
}

func TestBotGroupAuthorizationURL(t *testing.T) {
	link := botGroupAuthorizationURL(" @GroupSearchBot ")
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "https" || u.Host != "t.me" || u.Path != "/GroupSearchBot" || u.Query().Get("startgroup") != "manage" {
		t.Fatal("invalid administrator invitation", link, err)
	}
	// The official + separators decode as spaces in a conventional URL query.
	rights := strings.Fields(u.Query().Get("admin"))
	wantRights := []string{"delete_messages", "restrict_members", "pin_messages"}
	for _, key := range wantRights {
		if !slices.Contains(rights, key) {
			t.Fatalf("invitation omits supported group permission %s", key)
		}
	}
	if !slices.Equal(rights, wantRights) {
		t.Fatalf("invitation requests more than the three moderation permissions: %v", rights)
	}
	for _, key := range []string{"change_info", "invite_users", "manage_topics", "promote_members", "manage_video_chats", "manage_chat", "post_stories", "edit_stories", "delete_stories", "manage_tags", "post_messages", "edit_messages", "manage_direct_messages", "send_welcome_messages", "anonymous"} {
		if slices.Contains(rights, key) {
			t.Fatalf("invitation requests an unnecessary permission %s", key)
		}
	}
	for _, username := range []string{"", "@", "bot?start=evil", "bot/path", "bot&admin=x", strings.Repeat("x", 33)} {
		if link := botGroupAuthorizationURL(username); link != "" {
			t.Fatal("unsafe bot username produced a link", username, link)
		}
	}
	if botGroupAuthorizationURL("sooo") == "" {
		t.Fatal("short collectible bot username was rejected")
	}
}

func TestBotGroupNativeWelcomeRightDoesNotBlockSearch(t *testing.T) {
	for _, chat := range []Row{{"type": "group"}, {"type": "supergroup"}, {"type": "supergroup", "is_forum": true}} {
		member := fullGroupBotMember(Row{"id": 1}, "administrator")
		member["can_send_welcome_messages"] = false
		if missing := groupAdminMissingRights(chat, member); len(missing) != 0 {
			t.Fatalf("locked native welcome right blocks an otherwise authorized chat: %v", missing)
		}
		delete(member, "can_send_welcome_messages")
		if missing := groupAdminMissingRights(chat, member); len(missing) != 0 {
			t.Fatalf("older API response without native welcome right blocks search: %v", missing)
		}
		member["can_delete_messages"] = false
		if missing := groupAdminMissingRights(chat, member); !slices.Contains(missing, "删除消息") {
			t.Fatalf("welcome compatibility bypassed deletion permission: %v", missing)
		}
	}
}

func TestBotGroupLegacyPermissionCacheUpgrade(t *testing.T) {
	f := newBotGroupFixture(t, "supergroup", 0)
	botID := integer(f.bot["id"])
	if _, err := f.a.rememberSecurityGroup(botID, f.chat, 0); err != nil {
		t.Fatal(err)
	}
	f.botMember["can_send_welcome_messages"] = false
	cacheDenial := func(missing string) {
		t.Helper()
		_, err := f.a.DB.Exec("UPDATE ts_bot_groups SET status='administrator',search_ready=0,rights_checked_at=?,missing_rights=? WHERE bot_id=? AND chat_id=?", time.Now().Unix(), missing, botID, f.chat["id"])
		if err != nil {
			t.Fatal(err)
		}
		f.calls = nil
	}
	cacheDenial("添加管理员")
	if err := f.a.requireGroupSearchPermissions(context.Background(), botID, f.chat); err != nil {
		t.Fatal("legacy denial was not refreshed immediately", err)
	}
	if len(f.calls) != 1 || str(f.calls[0]["method"]) != "getChatMember" {
		t.Fatal("legacy cache was accepted without live membership confirmation", f.calls)
	}
	f.calls = nil
	if err := f.a.requireGroupSearchPermissions(context.Background(), botID, f.chat); err != nil || len(f.calls) != 0 {
		t.Fatal("recovered permissions should reuse normal cache", err, f.calls)
	}
	f.botMember["can_delete_messages"] = false
	cacheDenial("管理欢迎消息、删除消息")
	if err := f.a.requireGroupSearchPermissions(context.Background(), botID, f.chat); err == nil {
		t.Fatal("legacy welcome denial bypassed a genuinely missing permission")
	}
	row, err := one(f.a.DB, "SELECT search_ready,missing_rights FROM ts_bot_groups WHERE bot_id=? AND chat_id=?", botID, f.chat["id"])
	if err != nil || boolean(row["search_ready"]) || str(row["missing_rights"]) != "删除消息" {
		t.Fatal("refreshed denial did not preserve the actionable missing permission", row, err)
	}
}

func TestBotAdministratorRightsSynchronizationFailureAndRecovery(t *testing.T) {
	for _, target := range []bool{false, true} {
		t.Run(map[bool]string{false: "group", true: "channel"}[target], func(t *testing.T) {
			failure := &TelegramError{Code: 429, RetryAfter: 37, Description: "fixture rate limit"}
			fail := true
			calls := []Row{}
			a := &App{}
			a.TelegramCall = func(_ context.Context, method string, params Row) (Row, error) {
				if method != "setMyDefaultAdministratorRights" {
					t.Fatal("unexpected API call", method)
				}
				calls = append(calls, decode(encode(params)))
				if fail && boolean(params["for_channels"]) == target {
					return nil, failure
				}
				return Row{"ok": true}, nil
			}
			err := a.syncBotAdministratorRights(context.Background())
			var telegramError *TelegramError
			if !errors.Is(err, failure) || !errors.As(err, &telegramError) || telegramError.RetryAfter != 37 {
				t.Fatal("permission synchronization lost retry metadata", err)
			}
			scope := map[bool]string{false: "群组", true: "频道"}[target]
			if !strings.Contains(err.Error(), scope) || len(calls) != map[bool]int{false: 1, true: 2}[target] {
				t.Fatal("permission synchronization did not stop at the failed scope", err, calls)
			}
			fail, calls = false, nil
			if err = a.syncBotAdministratorRights(context.Background()); err != nil {
				t.Fatal(err)
			}
			if len(calls) != 2 || boolean(calls[0]["for_channels"]) || !boolean(calls[1]["for_channels"]) {
				t.Fatal("retry did not synchronize both chat scopes")
			}
			for i, call := range calls {
				expected := botDefaultAdministratorRights(i == 1)
				if encode(call["rights"]) != encode(expected) {
					t.Fatal("unexpected default administrator rights", call)
				}
			}
		})
	}
}

func TestBotAdministratorRightsSynchronizationRequiresConfirmation(t *testing.T) {
	for _, result := range []Row{nil, {}, {"ok": false}} {
		a := &App{TelegramCall: func(context.Context, string, Row) (Row, error) { return result, nil }}
		if err := a.syncBotAdministratorRights(context.Background()); err == nil {
			t.Fatal("unconfirmed permission update was accepted")
		}
	}
}
