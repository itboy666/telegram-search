package app

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func setGroupSearchFixture(t *testing.T, f *botGroupFixture, enabled bool) {
	t.Helper()
	if _, err := f.a.DB.Exec("UPDATE ts_bot_groups SET search_enabled=? WHERE bot_id=? AND chat_id=?", enabled, f.bot["id"], f.chat["id"]); err != nil {
		t.Fatal(err)
	}
	f.calls = nil
}

func assertGroupSearchDisabledAlert(t *testing.T, f *botGroupFixture) {
	t.Helper()
	if len(f.calls) != 1 || str(f.calls[0]["method"]) != "answerCallbackQuery" {
		t.Fatalf("disabled search must only answer the callback: %v", f.calls)
	}
	params := object(f.calls[0]["params"])
	if !boolean(params["show_alert"]) || str(params["text"]) != groupSearchDisabledMessage {
		t.Fatalf("disabled search did not explain the group setting: %v", params)
	}
}

func assertGroupSearchDisabledError(t *testing.T, err error) {
	t.Helper()
	var domain *DomainError
	if !errors.As(err, &domain) || domain.Status != 403 || domain.Message != groupSearchDisabledMessage {
		t.Fatalf("search entry bypassed the disabled setting: %v", err)
	}
}

func TestBotGroupSearchToggleIgnoresConversationAndRetainsManagement(t *testing.T) {
	f := newBotGroupFixture(t, "supergroup", 77)
	f.join()
	setGroupSearchFixture(t, f, false)
	for _, text := range []string{f.keyword, strings.Repeat("中", 11)} {
		f.update(Row{"message": catalogMerge(f.message(), Row{"text": text})})
		if len(f.calls) != 0 {
			t.Fatalf("disabled search replied to or deleted ordinary conversation: %v", f.calls)
		}
	}
	for _, text := range []string{"/search " + f.keyword, "/discover", "/search " + strings.Repeat("中", 11)} {
		f.calls = nil
		f.update(Row{"message": catalogMerge(f.message(), Row{"text": text})})
		if len(f.calls) != 1 || str(f.calls[0]["method"]) != "sendMessage" || f.lastMessage() != groupSearchDisabledMessage {
			t.Fatalf("explicit search did not report the disabled setting: %v", f.calls)
		}
	}
	for _, table := range []string{"bot_sessions", "bot_verifications"} {
		count, err := cCount(f.a.DB, "SELECT COUNT(*) FROM ts_"+table+" WHERE chat_id=?", f.chat["id"])
		if err != nil || count != 0 {
			t.Fatalf("disabled search created %s state: %d, %v", table, count, err)
		}
	}
	f.calls = nil
	f.update(Row{"message": catalogMerge(f.message(), Row{"text": "/start"})})
	if len(f.calls) != 1 || !strings.Contains(f.lastMessage(), "群搜索已关闭") ||
		!strings.Contains(encode(object(f.calls[0]["params"])["reply_markup"]), "set:search_enabled:1") {
		t.Fatal("disabled group lost its management and enable-search entry")
	}
	f.calls = nil
	f.update(Row{"message": catalogMerge(f.message(), Row{"text": "/groupsettings"})})
	if !strings.Contains(f.lastMessage(), "群搜索：已关闭") {
		t.Fatal("disabled group could not open its management panel")
	}
	// Content moderation is independent of search. Disabling search cannot
	// become an advertising bypass or an excuse to delete normal long chat.
	if _, err := f.a.DB.Exec("UPDATE ts_bot_groups SET ad_mode='links' WHERE bot_id=? AND chat_id=?", f.bot["id"], f.chat["id"]); err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	f.update(Row{"message": catalogMerge(f.message(), Row{"text": "https://fixture.invalid/advert"})})
	if len(f.calls) != 2 || str(f.calls[0]["method"]) != "getChatMember" || str(f.calls[1]["method"]) != "deleteMessage" {
		t.Fatalf("disabled search stopped independent advertisement moderation: %v", f.calls)
	}
	if integer(object(f.calls[1]["params"])["message_id"]) != integer(f.message()["message_id"]) {
		t.Fatal("moderation deleted a different message")
	}
}

func TestBotGroupSearchToggleBlocksOldResultsAndResumesAfterEnable(t *testing.T) {
	f := newBotGroupFixture(t, "supergroup", 77)
	f.join()
	f.seedResources()
	f.trustIfRequired()
	f.update(Row{"message": f.message()})
	before := f.session()
	setGroupSearchFixture(t, f, false)
	for _, action := range []string{"p2", "tchannel", "f1", "h"} {
		f.calls = nil
		f.update(Row{"callback_query": Row{
			"id": "search-toggle-old-result", "data": "s:" + str(before["id"]) + ":1:" + action,
			"from": f.from, "message": Row{"chat": f.chat, "message_id": before["message_id"], "message_thread_id": f.thread},
		}})
		assertGroupSearchDisabledAlert(t, f)
		if encode(f.session()) != encode(before) {
			t.Fatal("disabled result button changed the search session")
		}
	}
	f.calls = nil
	assertGroupSearchDisabledError(t, f.a.startSearch(context.Background(), f.message(), f.keyword, ""))
	if len(f.calls) != 0 {
		t.Fatal("direct disabled search invoked Telegram")
	}
	setGroupSearchFixture(t, f, true)
	f.update(Row{"callback_query": Row{
		"id": "search-toggle-resumed-result", "data": "s:" + str(before["id"]) + ":1:p2",
		"from": f.from, "message": Row{"chat": f.chat, "message_id": before["message_id"], "message_thread_id": f.thread},
	}})
	after := f.session()
	if integer(after["page"]) != 2 || integer(after["revision"]) != 2 ||
		len(f.calls) != 2 || str(f.calls[1]["method"]) != "editMessageText" {
		t.Fatalf("enabling group search did not restore valid pagination: %v", f.calls)
	}
}

func TestBotGroupSearchToggleBlocksPendingCaptchaAndResume(t *testing.T) {
	f := newBotGroupFixture(t, "supergroup", 77)
	f.join()
	policy := f.a.securityPolicy(integer(f.bot["id"]), integer(f.chat["id"]))
	challengeID, answer := randomHex(16), randomHex(6)
	if _, err := f.a.DB.Exec(
		"INSERT INTO ts_bot_verifications(bot_id,chat_id,user_id,challenge_id,method,policy_hash,state,answer_hashes,payload,pending_query,reply_context,message_id,thread_id,issued_at,challenge_until,expires_at) VALUES(?,?,?,?,'button',?,'pending',?,?,?,?,123,?,?,?,?)",
		f.bot["id"], f.chat["id"], f.from["id"], challengeID, policy["hash"],
		encode([]string{hash(answer)}), encode(Row{"choices": Row{answer: "验证"}}), f.keyword,
		encode(Row{"original_message": f.message()}), f.thread, time.Now().Unix(), time.Now().Unix()+180, future(time.Hour),
	); err != nil {
		t.Fatal(err)
	}
	before, err := one(f.a.DB, "SELECT * FROM ts_bot_verifications WHERE bot_id=? AND chat_id=? AND user_id=?", f.bot["id"], f.chat["id"], f.from["id"])
	if err != nil || before == nil {
		t.Fatal("pending captcha fixture missing", err)
	}
	setGroupSearchFixture(t, f, false)
	f.update(Row{"callback_query": Row{
		"id": "search-toggle-old-captcha", "data": "v:" + challengeID + ":" + answer,
		"from": f.from, "message": Row{"chat": f.chat, "message_id": before["message_id"], "message_thread_id": f.thread},
	}})
	assertGroupSearchDisabledAlert(t, f)
	after, err := one(f.a.DB, "SELECT * FROM ts_bot_verifications WHERE id=?", before["id"])
	if err != nil || encode(before) != encode(after) {
		t.Fatal("disabled search consumed or changed the pending captcha", err)
	}
	f.calls = nil
	assertGroupSearchDisabledError(t, f.a.resumeSecurity(context.Background(), before))
	if len(f.calls) != 0 {
		t.Fatal("resuming a captcha invoked Telegram after search was disabled")
	}
	// Replies to a former text captcha are ordinary conversation while the
	// group search switch is off; no stale challenge may start a new search.
	if _, err := f.a.DB.Exec("UPDATE ts_bot_verifications SET method='text' WHERE id=?", before["id"]); err != nil {
		t.Fatal(err)
	}
	f.update(Row{"message": catalogMerge(f.message(), Row{"text": answer, "reply_to_message": Row{"message_id": before["message_id"]}})})
	after, err = one(f.a.DB, "SELECT state FROM ts_bot_verifications WHERE id=?", before["id"])
	if err != nil || str(after["state"]) != "pending" || len(f.calls) != 0 {
		t.Fatal("a text reply consumed the disabled group's search captcha", err)
	}
	count, err := cCount(f.a.DB, "SELECT COUNT(*) FROM ts_bot_sessions WHERE chat_id=?", f.chat["id"])
	if err != nil || count != 0 {
		t.Fatal("disabled captcha or resumed search created a result", err)
	}
}

func TestBotGroupSearchToggleLeavesPrivateSearchAvailable(t *testing.T) {
	f := newBotGroupFixture(t, "private", 0)
	f.chat["id"] = f.from["id"]
	groupChat := Row{"id": -integer(f.from["id"]), "type": "supergroup", "title": "Disabled search fixture"}
	group, err := f.a.rememberSecurityGroup(integer(f.bot["id"]), groupChat, integer(f.from["id"]))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = f.a.DB.Exec("DELETE FROM ts_bot_groups WHERE id=?", group["id"])
	})
	if _, err := f.a.DB.Exec("UPDATE ts_bot_groups SET search_enabled=0 WHERE id=?", group["id"]); err != nil {
		t.Fatal(err)
	}
	f.seedResources()
	f.trustIfRequired()
	f.update(Row{"message": f.message()})
	if len(f.calls) != 1 || str(f.calls[0]["method"]) != "sendMessage" {
		t.Fatalf("a disabled group affected the same user's private search: %v", f.calls)
	}
	f.assertSearchReply(object(f.calls[0]["params"]))
	f.session()
}
