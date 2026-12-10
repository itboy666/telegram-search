package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func panelTestCallback(botID, chatID, actorID int64, action string) Row {
	return Row{"id": "panel-fixture", "data": groupPanelData(chatID, action), "from": Row{"id": actorID}, "message": Row{"message_id": int64(123), "chat": Row{"id": chatID, "type": "supergroup"}, "from": Row{"id": botID, "is_bot": true}}}
}

func TestGroupPanelRejectsCopiedAndForeignButtons(t *testing.T) {
	const botID, chatID, actorID = int64(100), int64(-100001), int64(200)
	valid := panelTestCallback(botID, chatID, actorID, "home")
	if action, err := groupPanelCallbackAction(valid, botID); err != nil || action != "home" {
		t.Fatal("valid group panel rejected", action, err)
	}
	for _, test := range []struct {
		name string
		edit func(Row)
	}{
		{"different_chat", func(cb Row) { object(object(cb["message"])["chat"])["id"] = chatID - 1 }},
		{"private_chat", func(cb Row) { object(object(cb["message"])["chat"])["type"] = "private" }},
		{"other_bot", func(cb Row) { object(object(cb["message"])["from"])["id"] = botID + 1 }},
		{"non_bot_author", func(cb Row) { object(object(cb["message"])["from"])["is_bot"] = false }},
		{"bot_actor", func(cb Row) { object(cb["from"])["is_bot"] = true }},
		{"inline_mode", func(cb Row) { delete(cb, "message") }},
		{"forward", func(cb Row) { object(cb["message"])["forward_origin"] = Row{"type": "channel"} }},
		{"invalid_chat_id", func(cb Row) { cb["data"] = "g:-oops:home" }},
	} {
		t.Run(test.name, func(t *testing.T) {
			cb := decode(encode(valid))
			test.edit(cb)
			if _, err := groupPanelCallbackAction(cb, botID); err == nil {
				t.Fatal("invalid management context was accepted")
			}
		})
	}
}

func TestGroupPanelButtonsHaveBoundedPayloadsAndExplicitStates(t *testing.T) {
	a := &App{Root: "../../.."}
	group := Row{"id": 1, "chat_id": int64(-1001234567890), "title": "测试交流群", "ad_mode": "off", "verify_mode": "inherit", "join_verify_mode": "off"}
	for _, page := range []string{"home", "ads", "verify", "join", "welcome", "limits", "words", "schedule", "autoreply"} {
		view := a.groupPanelView(context.Background(), 100, group, page)
		buttons := rowsOfRows(object(view["reply_markup"])["inline_keyboard"])
		if len(buttons) == 0 || str(view["text"]) == "" {
			t.Fatalf("page %s is empty", page)
		}
		for _, row := range buttons {
			for _, button := range row {
				data := str(button["callback_data"])
				if len(data) > 64 || !strings.HasPrefix(data, "g:-1001234567890:") {
					t.Fatalf("invalid Telegram payload on %s: %q", page, data)
				}
				if strings.Contains(data, "toggle") || str(button["icon_custom_emoji_id"]) == "" {
					t.Fatalf("button must use explicit values and Telegram iOS icon: %#v", button)
				}
			}
		}
	}
	for _, action := range []string{"set:inviter_id:99", "set:search_ready:1", "set:message_max_lines:101", "preset:unknown"} {
		if _, _, err := groupPanelChanges(action); err == nil {
			t.Fatal("privileged or invalid setting accepted", action)
		}
	}
	strict, page, err := groupPanelChanges("preset:strict")
	if err != nil || page != "ads" || integer(strict["message_max_chars"]) != 50 || integer(strict["message_max_lines"]) != 3 || str(strict["ad_mode"]) != "strict" {
		t.Fatal("strict preset differs from displayed explanation", strict, err)
	}
}

func TestGroupPanelPermissionsAndLiveRecheckMySQL(t *testing.T) {
	a := newCatalogKeywordSearchFixture(t)
	ctx := context.Background()
	const botID, chatID, actorID, inviterID = int64(223344), int64(-100223344), int64(889900), int64(889901)
	chat := Row{"id": chatID, "type": "supergroup", "title": "Panel fixture"}
	group, err := a.rememberSecurityGroup(botID, chat, inviterID)
	if err != nil {
		t.Fatal(err)
	}
	role := "member"
	var edits, answers, checks int
	var editError error
	a.TelegramCall = func(_ context.Context, method string, params Row) (Row, error) {
		switch method {
		case "getChatMember":
			if integer(params["user_id"]) == botID {
				checks++
				member := fullGroupBotMember(Row{"id": botID}, "administrator")
				member["can_send_welcome_messages"] = false
				return member, nil
			}
			return Row{"status": role}, nil
		case "getChat":
			return chat, nil
		case "editMessageText":
			edits++
			return Row{"message_id": 123}, editError
		case "answerCallbackQuery":
			answers++
			return Row{"ok": true}, nil
		default:
			t.Fatalf("unexpected call %s", method)
			return nil, nil
		}
	}
	cb := panelTestCallback(botID, chatID, actorID, "set:block_forwards:1")
	if err := a.groupPanelCallback(ctx, cb, botID); err == nil || !strings.Contains(err.Error(), "管理员") {
		t.Fatal("ordinary member edited group settings", err)
	}
	stored, _ := one(a.DB, "SELECT * FROM ts_bot_groups WHERE id=?", group["id"])
	if boolean(stored["block_forwards"]) || edits != 0 {
		t.Fatal("unauthorized request mutated group state")
	}
	search := panelTestCallback(botID, chatID, actorID, "search")
	if err := a.groupPanelCallback(ctx, search, botID); err != nil || answers != 1 || edits != 0 {
		t.Fatal("ordinary members should access search instructions only", err)
	}
	answers = 0
	role = "administrator"
	if err := a.groupPanelCallback(ctx, cb, botID); err != nil {
		t.Fatal(err)
	}
	stored, _ = one(a.DB, "SELECT * FROM ts_bot_groups WHERE id=?", group["id"])
	if !boolean(stored["block_forwards"]) || integer(stored["updated_by"]) != actorID || edits != 1 || answers != 1 {
		t.Fatal("admin choice not saved/rendered", stored, edits, answers)
	}
	editError = &TelegramError{Code: 400, Description: "Bad Request: message is not modified"}
	if err := a.groupPanelCallback(ctx, cb, botID); err != nil {
		t.Fatal("repeated explicit action should be harmless", err)
	}
	stored, _ = one(a.DB, "SELECT * FROM ts_bot_groups WHERE id=?", group["id"])
	if !boolean(stored["block_forwards"]) {
		t.Fatal("repeated stale button inverted setting")
	}
	editError = nil
	cb["data"] = groupPanelData(chatID, "check")
	if _, err := a.DB.Exec("UPDATE ts_bot_groups SET search_ready=0,rights_checked_at=UNIX_TIMESTAMP(),missing_rights='管理欢迎消息' WHERE id=?", group["id"]); err != nil {
		t.Fatal(err)
	}
	before := checks
	if err := a.groupPanelCallback(ctx, cb, botID); err != nil {
		t.Fatal(err)
	}
	stored, _ = one(a.DB, "SELECT * FROM ts_bot_groups WHERE id=?", group["id"])
	if checks <= before || !boolean(stored["search_ready"]) || str(stored["missing_rights"]) != "" {
		t.Fatal("recheck did not bypass stale permission cache", stored)
	}
	// The recorded inviter can configure while still a member, but loses access on leaving.
	role = "member"
	cb = panelTestCallback(botID, chatID, inviterID, "set:welcome_enabled:0")
	if err := a.groupPanelCallback(ctx, cb, botID); err != nil {
		t.Fatal("current inviter blocked", err)
	}
	role = "left"
	if err := a.groupPanelCallback(ctx, cb, botID); err == nil {
		t.Fatal("departed inviter retained group management")
	}
	// An absent panel should produce an actionable callback alert, never a duplicate message.
	role = "administrator"
	editError = &TelegramError{Code: 400, Description: "Bad Request: message to edit not found"}
	if err := a.groupPanelCallback(ctx, cb, botID); err != nil {
		t.Fatal("deleted panel not handled", err)
	}
	var domain *DomainError
	invalid := panelTestCallback(botID, chatID, actorID, "set:inviter_id:77")
	if err := a.groupPanelCallback(ctx, invalid, botID); !errors.As(err, &domain) || domain.Status != 422 {
		t.Fatal("unexposed settings accepted", err)
	}
	if err := a.saveSetting("bot_security", encode(Row{"group_mode": "math", "allow_group_override": 0})); err != nil {
		t.Fatal(err)
	}
	view := a.groupPanelView(ctx, botID, catalogMerge(stored, Row{"verify_mode": "off"}), "verify")
	if !strings.Contains(str(view["text"]), "实际生效：四则运算") || !strings.Contains(str(view["text"]), "总后台统一管理") {
		t.Fatal("forced global verification reported stale local selection", view)
	}
	if strings.Contains(encode(view["reply_markup"]), "set:verify_mode:") {
		t.Fatal("globally enforced verification exposed settings buttons")
	}
}

func TestGroupPanelUpdateQueuesAndPreservesPanelMySQL(t *testing.T) {
	f := newChatUpdateFixture(t, "supergroup")
	transport := f.a.TelegramCall
	f.a.TelegramCall = func(ctx context.Context, method string, params Row) (Row, error) {
		if method == "answerCallbackQuery" {
			f.calls = append(f.calls, Row{"method": method, "params": params})
			return Row{"ok": true}, nil
		}
		return transport(ctx, method, params)
	}
	cb := panelTestCallback(integer(f.bot["id"]), integer(f.chat["id"]), integer(f.from["id"]), "update")
	object(cb["message"])["chat"] = f.chat
	if err := f.a.groupPanelCallback(context.Background(), cb, integer(f.bot["id"])); err != nil {
		t.Fatal(err)
	}
	job, err := one(f.a.DB, "SELECT * FROM ts_bot_chat_refresh_jobs WHERE bot_id=? AND chat_id=?", f.bot["id"], f.chat["id"])
	if err != nil || job == nil || str(job["state"]) != "pending" || integer(job["requested_by"]) != integer(f.from["id"]) {
		t.Fatal("update button failed to enqueue authenticated actor", job, err)
	}
	cleanup, err := one(f.a.DB, "SELECT * FROM ts_bot_transient_messages WHERE bot_id=? AND chat_id=?", f.bot["id"], f.chat["id"])
	if err != nil || cleanup == nil || integer(cleanup["message_id"]) == integer(object(cb["message"])["message_id"]) || integer(cleanup["source_message_id"]) != integer(object(cb["message"])["message_id"]) {
		t.Fatal("update receipt cleanup targeted management panel", cleanup, err)
	}
	for _, call := range f.calls {
		switch str(call["method"]) {
		case "getChat", "getChatMemberCount", "deleteMessage":
			t.Fatal("update click synchronously refreshed or deleted content", call)
		}
	}
	resetClickThrottle := func() {
		t.Helper()
		if _, err := f.a.DB.Exec("DELETE FROM ts_rate_limits WHERE bucket=?", fmt.Sprintf("chat-update-trigger:%d:%d", integer(f.bot["id"]), integer(f.chat["id"]))); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.a.DB.Exec("UPDATE ts_bot_chat_refresh_jobs SET state='done',completed_at=?,request_message_id=900 WHERE id=?", time.Now().UnixMilli(), job["id"]); err != nil {
		t.Fatal(err)
	}
	resetClickThrottle()
	if err := f.a.groupPanelCallback(context.Background(), cb, integer(f.bot["id"])); err != nil {
		t.Fatal(err)
	}
	job, _ = one(f.a.DB, "SELECT * FROM ts_bot_chat_refresh_jobs WHERE id=?", job["id"])
	if str(job["state"]) != "done" {
		t.Fatal("panel skipped update cooldown")
	}
	past := time.Now().Add(-2 * time.Minute).UnixMilli()
	if _, err := f.a.DB.Exec("UPDATE ts_bot_chat_refresh_jobs SET completed_at=?,requested_at=? WHERE id=?", past, past, job["id"]); err != nil {
		t.Fatal(err)
	}
	resetClickThrottle()
	if err := f.a.groupPanelCallback(context.Background(), cb, integer(f.bot["id"])); err != nil {
		t.Fatal(err)
	}
	job, _ = one(f.a.DB, "SELECT * FROM ts_bot_chat_refresh_jobs WHERE id=?", job["id"])
	if str(job["state"]) != "pending" || integer(job["request_message_id"]) != 900 {
		t.Fatal("same panel did not requeue or lowered command replay fence", job)
	}
	if _, err := f.a.DB.Exec("UPDATE ts_bot_chat_refresh_jobs SET state='done',completed_at=?,requested_at=? WHERE id=?", past, past, job["id"]); err != nil {
		t.Fatal(err)
	}
	resetClickThrottle()
	if err := f.a.botChatUpdate(context.Background(), f.message(), integer(f.bot["id"]), ""); err != nil {
		t.Fatal(err)
	}
	job, _ = one(f.a.DB, "SELECT * FROM ts_bot_chat_refresh_jobs WHERE id=?", job["id"])
	if str(job["state"]) != "done" || integer(job["request_message_id"]) != 900 {
		t.Fatal("replayed old /update bypassed command fence", job)
	}
}

func TestGroupPanelSendRetriesMissingReply(t *testing.T) {
	a := &App{}
	params := Row{"chat_id": int64(-1001), "text": "群管理", "reply_parameters": Row{"message_id": 123, "allow_sending_without_reply": true}, "message_thread_id": 77}
	calls := 0
	a.TelegramCall = func(_ context.Context, method string, payload Row) (Row, error) {
		calls++
		if method != "sendMessage" || integer(payload["chat_id"]) != -1001 || integer(payload["message_thread_id"]) != 77 {
			t.Fatal("retry changed target or topic", payload)
		}
		if calls == 1 {
			return nil, &TelegramError{Code: 400, Description: "Bad Request: reply message not found"}
		}
		if payload["reply_parameters"] != nil {
			t.Fatal("missing quote was retained on retry")
		}
		return Row{"message_id": 900}, nil
	}
	if err := a.sendGroupPanelMessage(context.Background(), 99, params); err != nil || calls != 2 || params["reply_parameters"] == nil {
		t.Fatal("missing reply fallback failed or changed input", calls, err)
	}
}
