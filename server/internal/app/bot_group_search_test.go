package app

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestGroupSearchSwitchMarkupAndValidation(t *testing.T) {
	a := &App{Root: "../../.."}
	for _, tc := range []struct {
		name, label, action, status string
		group                       Row
	}{
		{"default", "关闭群搜索", "set:search_enabled:0", "等待授权", Row{}},
		{"enabled", "关闭群搜索", "set:search_enabled:0", "已开启", Row{"search_enabled": 1, "search_ready": 1, "status": "administrator"}},
		{"disabled", "开启群搜索", "set:search_enabled:1", "已关闭", Row{"search_enabled": 0, "search_ready": 1, "status": "administrator"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			group := catalogMerge(tc.group, Row{"chat_id": int64(-1001), "title": "群搜索测试"})
			view := a.groupPanelView(context.Background(), 99, group, "home")
			rows := rowsOfRows(object(view["reply_markup"])["inline_keyboard"])
			if len(rows) == 0 || len(rows[0]) != 1 {
				t.Fatal("search switch must occupy its own first row")
			}
			button := rows[0][0]
			if str(button["text"]) != tc.label || str(button["callback_data"]) != groupPanelData(-1001, tc.action) || str(button["icon_custom_emoji_id"]) == "" {
				t.Fatal("search switch action or iOS icon is incorrect", button)
			}
			if !strings.Contains(str(view["text"]), tc.status) {
				t.Fatal("search status differs from switch or permission state", view["text"])
			}
		})
	}
	for _, action := range []string{"set:search_enabled:0", "set:search_enabled:1"} {
		values, page, err := groupPanelChanges(action)
		if err != nil || len(values) != 1 || page != "home" {
			t.Fatal("search switch rejected", action, err)
		}
	}
	for _, value := range []string{"2", "-1", "true", "", "01"} {
		if _, _, err := groupPanelChanges("set:search_enabled:" + value); err == nil {
			t.Fatal("invalid search switch accepted", value)
		}
	}
	// A private search requires no group lookup, including when no database exists.
	if err := a.requireGroupSearchEnabled(99, 1001); err != nil {
		t.Fatal("group switch affected private search", err)
	}
	if welcome := groupSearchWelcome(nil, false); !strings.Contains(welcome, "群搜索已关闭") || strings.Contains(welcome, "群搜索已开启") {
		t.Fatal("onboarding advertised disabled group search", welcome)
	}
}

func TestGroupSearchSwitchDoesNotRequireUnrelatedCapabilities(t *testing.T) {
	ctx := context.Background()
	group := Row{"bot_id": 99, "chat_id": -1001, "ad_mode": "links", "join_verify_mode": "emoji", "message_max_chars": 50}
	calls := 0
	a := &App{TelegramCall: func(_ context.Context, _ string, _ Row) (Row, error) {
		calls++
		return nil, errors.New("bot no longer has moderation permissions")
	}}
	for _, values := range []Row{
		{"search_enabled": 0},
		{"search_enabled": 1},
		{"search_enabled": 0, "ad_mode": "links", "join_verify_mode": "emoji", "message_max_chars": int64(50)},
	} {
		if err := a.checkGroupCapabilities(ctx, group, values); err != nil || calls != 0 {
			t.Fatal("search-only edit required unrelated moderation capabilities", err)
		}
	}
	for _, values := range []Row{
		{"search_enabled": 0, "ad_mode": "strict"},
		{"search_enabled": 0, "message_max_chars": 100},
		{"ad_mode": "links"},
	} {
		before := calls
		if err := a.checkGroupCapabilities(ctx, group, values); err == nil || calls <= before {
			t.Fatal("moderation edit bypassed capability check", values, err)
		}
	}
}

func TestGroupSearchSwitchAuthorizedPersistentAndIdempotentMySQL(t *testing.T) {
	a := newCatalogKeywordSearchFixture(t)
	ctx := context.Background()
	const botID, chatID, inviterID, memberID = int64(9911), int64(-1009911), int64(9922), int64(9933)
	chat := Row{"id": chatID, "type": "supergroup", "title": "Search switch fixture"}
	group, err := a.rememberSecurityGroup(botID, chat, inviterID)
	if err != nil || !groupSearchEnabled(group) {
		t.Fatal("new group did not default to search enabled", err)
	}
	memberRole := "member"
	self := fullGroupBotMember(Row{"id": botID}, "administrator")
	var edited, answered Row
	a.TelegramCall = func(_ context.Context, method string, params Row) (Row, error) {
		switch method {
		case "getChatMember":
			if integer(params["user_id"]) == botID {
				return self, nil
			}
			return Row{"status": memberRole}, nil
		case "getChat":
			return chat, nil
		case "editMessageText":
			edited = params
			return Row{"message_id": 123}, nil
		case "answerCallbackQuery":
			answered = params
			return Row{"ok": true}, nil
		case "sendMessage":
			return Row{"message_id": 124}, nil
		default:
			t.Fatalf("unexpected Telegram call %s", method)
			return nil, nil
		}
	}
	stored := func() Row {
		t.Helper()
		row, readErr := one(a.DB, "SELECT * FROM ts_bot_groups WHERE id=?", group["id"])
		if readErr != nil || row == nil {
			t.Fatal("read group failed", readErr)
		}
		return row
	}
	disable := panelTestCallback(botID, chatID, memberID, "set:search_enabled:0")
	if err := a.groupPanelCallback(ctx, disable, botID); err == nil || !groupSearchEnabled(stored()) || edited != nil {
		t.Fatal("ordinary member changed group search", err)
	}
	// The current inviter is allowed even when only a member, and an unrelated
	// moderation rule with lost permissions cannot prevent switching search off.
	if _, err := a.DB.Exec("UPDATE ts_bot_groups SET ad_mode='links' WHERE id=?", group["id"]); err != nil {
		t.Fatal(err)
	}
	self = fullGroupBotMember(Row{"id": botID}, "member")
	object(disable["from"])["id"] = inviterID
	for i := 0; i < 2; i++ {
		if err := a.groupPanelCallback(ctx, disable, botID); err != nil || groupSearchEnabled(stored()) || !strings.Contains(str(edited["text"]), "群搜索：已关闭") || str(answered["text"]) != "群搜索：已关闭" {
			t.Fatal("inviter could not disable search idempotently", err)
		}
	}
	if integer(stored()["updated_by"]) != inviterID {
		t.Fatal("search change did not record actor")
	}
	self = fullGroupBotMember(Row{"id": botID}, "administrator")
	check := panelTestCallback(botID, chatID, inviterID, "check")
	if err := a.groupPanelCallback(ctx, check, botID); err != nil || groupSearchEnabled(stored()) || !boolean(stored()["search_ready"]) || !strings.Contains(str(answered["text"]), "群搜索：已关闭") {
		t.Fatal("permission recheck reset the switch or reported enabled search", err)
	}
	if err := a.Membership(ctx, Row{
		"chat": chat, "from": Row{"id": inviterID},
		"old_chat_member": Row{"status": "left"}, "new_chat_member": self,
	}, botID); err != nil || groupSearchEnabled(stored()) {
		t.Fatal("membership refresh reset search choice", err)
	}
	if err := a.requireGroupSearchPermissions(ctx, botID, chat); err != nil {
		t.Fatal("disabled search blocked shared permission checks used by metadata updates", err)
	}
	enable := panelTestCallback(botID, chatID, inviterID, "set:search_enabled:1")
	memberRole = "left"
	if err := a.groupPanelCallback(ctx, enable, botID); err == nil || groupSearchEnabled(stored()) {
		t.Fatal("departed inviter enabled search", err)
	}
	memberRole = "administrator"
	object(enable["from"])["id"] = memberID
	self = fullGroupBotMember(Row{"id": botID}, "member")
	if err := a.groupPanelCallback(ctx, enable, botID); err != nil || !groupSearchEnabled(stored()) || boolean(stored()["search_ready"]) || !strings.Contains(str(answered["text"]), "等待授权") {
		t.Fatal("enable should retain pending permission state", err)
	}
	if err := a.requireGroupSearchPermissions(ctx, botID, chat); err == nil {
		t.Fatal("search switch bypassed missing bot permissions")
	}
	self = fullGroupBotMember(Row{"id": botID}, "administrator")
	if err := a.groupPanelCallback(ctx, enable, botID); err != nil || !groupSearchEnabled(stored()) || !boolean(stored()["search_ready"]) || str(answered["text"]) != "群搜索：已开启" {
		t.Fatal("administrator could not enable permitted search", err)
	}
}
