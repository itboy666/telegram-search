package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestGroupReplyValidationAndDeterministicMatching(t *testing.T) {
	value, err := validateGroupReply(Row{"keyword": "  ＰＨＰ　服务 ", "content": "请联系管理员"}, true)
	if err != nil || str(value["keyword_normalized"]) != "php 服务" || str(value["match_mode"]) != "fuzzy" || integer(value["enabled"]) != 1 {
		t.Fatal("reply defaults or Unicode normalization failed", value, err)
	}
	if _, err = validateGroupReply(Row{"keyword": "测试", "content": strings.Repeat("😀", 1751)}, true); err == nil {
		t.Fatal("Telegram UTF-16 message limit was bypassed")
	}
	if _, err = validateGroupReply(Row{"keyword": "测试", "content": strings.Repeat("😀", 1750)}, true); err != nil {
		t.Fatal("valid emoji content rejected", err)
	}
	for _, input := range []Row{
		{"keyword": " ", "content": "回复"}, {"keyword": "多\n行", "content": "回复"},
		{"keyword": "测试", "content": ""}, {"keyword": "测试", "content": "回复", "match_mode": []any{"exact"}},
		{"keyword": "测试", "content": "回复", "enabled": 2}, {"hit_count": 5},
	} {
		if _, err := validateGroupReply(input, true); err == nil {
			t.Fatal("invalid or derived field accepted", input)
		}
	}
	rules := []Row{
		{"id": 9, "keyword_normalized": "php", "match_mode": "fuzzy"},
		{"id": 5, "keyword_normalized": "php 服务", "match_mode": "fuzzy"},
		{"id": 3, "keyword_normalized": "php 服务", "match_mode": "exact"},
		{"id": 2, "keyword_normalized": "php 服务", "match_mode": "exact"},
	}
	if selected := selectGroupReply("php 服务", rules); integer(selected["id"]) != 2 {
		t.Fatal("exact rule and lower ID must win", selected)
	}
	if selected := selectGroupReply("请问 php 服务在哪", rules); integer(selected["id"]) != 5 {
		t.Fatal("longest fuzzy keyword must win", selected)
	}
	if selected := selectGroupReply("无关键词", rules); selected != nil {
		t.Fatal("unmatched message received a reply", selected)
	}
	if input, err := groupReplyCommandInput("服务器 | 请联系值班人员"); err != nil || str(input["match_mode"]) != "fuzzy" || str(input["keyword"]) != "服务器" {
		t.Fatal("implicit fuzzy command failed", input, err)
	}
	if input, err := groupReplyCommandInput("exact 服务器 | 请联系 | 值班人员"); err != nil || str(input["content"]) != "请联系 | 值班人员" {
		t.Fatal("explicit mode or content delimiters failed", input, err)
	}
}

func newGroupReplyFixture(t *testing.T) (*botGroupFixture, Row) {
	t.Helper()
	f := newBotGroupFixture(t, "supergroup", 77)
	f.join()
	setGroupSearchFixture(t, f, false)
	group, err := one(f.a.DB, "SELECT * FROM ts_bot_groups WHERE bot_id=? AND chat_id=?", f.bot["id"], f.chat["id"])
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.DB.Exec("UPDATE ts_bot_groups SET keyword_replies_enabled=1,spam_enabled=0 WHERE id=?", group["id"]); err != nil {
		t.Fatal(err)
	}
	resetGroupReplyTestGate(t, f)
	t.Cleanup(func() {
		_, _ = f.a.DB.Exec("DELETE FROM ts_bot_group_reply_deliveries WHERE bot_id=? AND chat_id=?", f.bot["id"], f.chat["id"])
		_, _ = f.a.DB.Exec("DELETE FROM ts_bot_group_reply_rules WHERE group_id=?", group["id"])
		_, _ = f.a.DB.Exec("DELETE FROM ts_audit_logs WHERE detail LIKE ?", fmt.Sprintf("群记录 #%d，回复规则 #%%", integer(group["id"])))
		_, _ = f.a.DB.Exec("DELETE FROM ts_rate_limits WHERE bucket LIKE ? OR bucket=?", fmt.Sprintf("group-reply-%%:%d:%d%%", integer(f.bot["id"]), integer(f.chat["id"])), fmt.Sprintf("group-reply-bot:%d", integer(f.bot["id"])))
		_, _ = f.a.DB.Exec("DELETE FROM ts_bot_group_announcement_gates WHERE bot_id=? AND group_id=?", f.bot["id"], group["id"])
	})
	f.calls = nil
	return f, group
}

func resetGroupReplyTestGate(t *testing.T, f *botGroupFixture) {
	t.Helper()
	_, err := f.a.DB.Exec("UPDATE ts_bot_group_announcement_gates SET next_at=0 WHERE bot_id=? AND (group_id=0 OR group_id=(SELECT id FROM ts_bot_groups WHERE bot_id=? AND chat_id=?))", f.bot["id"], f.bot["id"], f.chat["id"])
	if err != nil {
		t.Fatal(err)
	}
}

func TestGroupReplyMySQLIndependentSearchQuoteFallbackAndDedupe(t *testing.T) {
	f, group := newGroupReplyFixture(t)
	rule, err := f.a.saveGroupReply(integer(group["id"]), 0, 0, integer(f.from["id"]), Row{"keyword": "服务器", "content": "请联系管理员"})
	if err != nil {
		t.Fatal(err)
	}
	failedQuote := false
	original := f.a.TelegramCall
	f.a.TelegramCall = func(ctx context.Context, method string, params Row) (Row, error) {
		if method == "sendMessage" && params["reply_parameters"] != nil && !failedQuote {
			failedQuote = true
			f.calls = append(f.calls, Row{"method": method, "params": decode(encode(params))})
			return nil, &TelegramError{Code: 400, Description: "Bad Request: reply message not found"}
		}
		return original(ctx, method, params)
	}
	message := catalogMerge(f.message(), Row{"text": "请问服务器怎么购买"})
	handled, err := f.a.GroupKeywordReply(context.Background(), message, integer(f.bot["id"]))
	if err != nil || !handled || len(f.calls) != 2 {
		t.Fatal("disabled search did not retain quoted auto reply", handled, err, f.calls)
	}
	first, second := object(f.calls[0]["params"]), object(f.calls[1]["params"])
	if integer(object(first["reply_parameters"])["message_id"]) != integer(message["message_id"]) || !boolean(object(first["reply_parameters"])["allow_sending_without_reply"]) {
		t.Fatal("auto reply did not quote its trigger", first)
	}
	if second["reply_parameters"] != nil || integer(second["message_thread_id"]) != 77 {
		t.Fatal("missing quote fallback changed its topic", second)
	}
	if handled, err := f.a.GroupKeywordReply(context.Background(), message, integer(f.bot["id"])); err != nil || !handled || len(f.calls) != 2 {
		t.Fatal("queue retry duplicated an auto reply", handled, err, f.calls)
	}
	stored, err := one(f.a.DB, "SELECT hit_count FROM ts_bot_group_reply_rules WHERE id=?", rule["id"])
	if err != nil || integer(stored["hit_count"]) != 1 {
		t.Fatal("successful reply was counted incorrectly", stored, err)
	}
	_, err = f.a.DB.Exec("UPDATE ts_bot_groups SET keyword_replies_enabled=0 WHERE id=?", group["id"])
	if err != nil {
		t.Fatal(err)
	}
	if handled, err := f.a.GroupKeywordReply(context.Background(), catalogMerge(message, Row{"message_id": int64(9821)}), integer(f.bot["id"])); err != nil || handled {
		t.Fatal("paused keyword replies still responded", handled, err)
	}
}

func TestGroupReplyMySQLFailedSendIsNotRepeatedAnd429CanRetry(t *testing.T) {
	f, group := newGroupReplyFixture(t)
	rule, err := f.a.saveGroupReply(integer(group["id"]), 0, 0, 0, Row{"keyword": "测试", "content": "回复"})
	if err != nil {
		t.Fatal(err)
	}
	fail := errors.New("connection reset after sending")
	sent := 0
	f.a.TelegramCall = func(context.Context, string, Row) (Row, error) {
		sent++
		return Row{"message_id": int64(888)}, fail
	}
	message := catalogMerge(f.message(), Row{"text": "测试"})
	for range 2 {
		if handled, err := f.a.GroupKeywordReply(context.Background(), message, integer(f.bot["id"])); err != nil || !handled {
			t.Fatal(handled, err)
		}
	}
	if sent != 1 {
		t.Fatal("ambiguous network error duplicated the reply", sent)
	}
	receipt, err := one(f.a.DB, "SELECT state FROM ts_bot_group_reply_deliveries WHERE bot_id=? AND chat_id=? AND message_id=?", f.bot["id"], f.chat["id"], message["message_id"])
	if err != nil || str(receipt["state"]) != "uncertain" {
		t.Fatal("ambiguous reply was not retained for diagnostics", receipt, err)
	}

	fail = &TelegramError{Code: 429, Description: "Too Many Requests", RetryAfter: 5}
	message["message_id"] = int64(9822)
	resetGroupReplyTestGate(t, f)
	if handled, err := f.a.GroupKeywordReply(context.Background(), message, integer(f.bot["id"])); !handled || !errors.Is(err, fail) {
		t.Fatal("429 metadata did not reach update queue", handled, err)
	}
	if handled, err := f.a.GroupKeywordReply(context.Background(), message, integer(f.bot["id"])); !handled || err == nil || sent != 2 {
		t.Fatal("reply retried before Telegram cooldown elapsed", handled, err, sent)
	}
	if _, err := f.a.DB.Exec("UPDATE ts_bot_group_reply_deliveries SET not_before=0 WHERE bot_id=? AND chat_id=? AND message_id=?", f.bot["id"], f.chat["id"], message["message_id"]); err != nil {
		t.Fatal(err)
	}
	fail = nil
	resetGroupReplyTestGate(t, f)
	if handled, err := f.a.GroupKeywordReply(context.Background(), message, integer(f.bot["id"])); !handled || err != nil || sent != 3 {
		t.Fatal("confirmed rejected send did not recover", handled, err, sent)
	}
	stored, err := one(f.a.DB, "SELECT hit_count FROM ts_bot_group_reply_rules WHERE id=?", rule["id"])
	if err != nil || integer(stored["hit_count"]) != 1 {
		t.Fatal("failed sends changed hit count", stored, err)
	}
}

func TestGroupReplyMySQLMessagePipelineKeepsManagementIndependent(t *testing.T) {
	f, group := newGroupReplyFixture(t)
	if _, err := f.a.saveGroupReply(integer(group["id"]), 0, 0, 0, Row{"keyword": "服务", "content": "请联系值班管理员"}); err != nil {
		t.Fatal(err)
	}
	f.update(Row{"message": catalogMerge(f.message(), Row{"text": "请问这个服务器服务如何续费"})})
	if len(f.calls) != 1 || str(f.calls[0]["method"]) != "sendMessage" || f.lastMessage() != "请联系值班管理员" {
		t.Fatal("disabled search pipeline did not retain keyword replies", f.calls)
	}
	if n, err := cCount(f.a.DB, "SELECT COUNT(*) FROM ts_bot_sessions WHERE chat_id=?", f.chat["id"]); err != nil || n != 0 {
		t.Fatal("auto reply also started a search", n, err)
	}
	if _, err := f.a.DB.Exec("UPDATE ts_bot_groups SET ad_mode='links' WHERE id=?", group["id"]); err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	resetGroupReplyTestGate(t, f)
	f.update(Row{"message": catalogMerge(f.message(), Row{"message_id": int64(8888), "text": "服务器 https://fixture.invalid/广告"})})
	if len(f.calls) != 2 || str(f.calls[0]["method"]) != "getChatMember" || str(f.calls[1]["method"]) != "deleteMessage" {
		t.Fatal("advertisement bypassed moderation through keyword match", f.calls)
	}
}

func TestGroupReplyMySQLPacingDefersDistinctMessages(t *testing.T) {
	f, group := newGroupReplyFixture(t)
	rule, err := f.a.saveGroupReply(integer(group["id"]), 0, 0, 0, Row{"keyword": "帮助", "content": "请查看置顶消息"})
	if err != nil {
		t.Fatal(err)
	}
	first := catalogMerge(f.message(), Row{"message_id": int64(9010), "text": "我需要帮助"})
	second := catalogMerge(f.message(), Row{"message_id": int64(9011), "text": "请帮忙提供帮助", "from": Row{"id": integer(f.from["id"]) + 1}})
	ctx := context.Background()
	if handled, err := f.a.GroupKeywordReply(ctx, first, integer(f.bot["id"])); err != nil || !handled {
		t.Fatal("first user's reply failed", handled, err)
	}
	handled, err := f.a.GroupKeywordReply(ctx, second, integer(f.bot["id"]))
	var pacing *TelegramError
	if !handled || !errors.As(err, &pacing) || pacing.Code != 429 || pacing.RetryAfter < 1 ||
		!botUpdateRetryable(err) || botUpdateRetryDelay(1, err) < time.Duration(pacing.RetryAfter)*time.Second {
		t.Fatal("ordinary send pacing was not deferred through the update queue", handled, err)
	}
	if len(f.calls) != 1 {
		t.Fatal("second user's message bypassed the shared pacing gate", f.calls)
	}
	receipt, err := one(f.a.DB, `SELECT state,not_before FROM ts_bot_group_reply_deliveries
		WHERE bot_id=? AND chat_id=? AND message_id=?`, f.bot["id"], f.chat["id"], second["message_id"])
	if err != nil || str(receipt["state"]) != "retry" || integer(receipt["not_before"]) <= time.Now().Unix() {
		t.Fatal("paced reply did not retain its pending delivery", receipt, err)
	}
	resetGroupReplyTestGate(t, f)
	if _, err := f.a.DB.Exec(`UPDATE ts_bot_group_reply_deliveries SET not_before=0
		WHERE bot_id=? AND chat_id=? AND message_id=?`, f.bot["id"], f.chat["id"], second["message_id"]); err != nil {
		t.Fatal(err)
	}
	if handled, err := f.a.GroupKeywordReply(ctx, second, integer(f.bot["id"])); err != nil || !handled || len(f.calls) != 2 {
		t.Fatal("queued second user's reply did not send when its gate became ready", handled, err, f.calls)
	}
	for _, message := range []Row{first, second} {
		if handled, err := f.a.GroupKeywordReply(ctx, message, integer(f.bot["id"])); err != nil || !handled || len(f.calls) != 2 {
			t.Fatal("completed deliveries were repeated after queue replay", handled, err, f.calls)
		}
	}
	for i, message := range []Row{first, second} {
		if integer(object(object(f.calls[i]["params"])["reply_parameters"])["message_id"]) != integer(message["message_id"]) {
			t.Fatal("queued reply quoted a different user message", f.calls[i])
		}
	}
	stored, err := one(f.a.DB, "SELECT hit_count FROM ts_bot_group_reply_rules WHERE id=?", rule["id"])
	if err != nil || integer(stored["hit_count"]) != 2 {
		t.Fatal("paced reply was lost or counted more than once", stored, err)
	}
}

func TestGroupReplyMySQLAdministrationAndConcurrentLimit(t *testing.T) {
	f, group := newGroupReplyFixture(t)
	ctx := context.Background()
	id := integer(group["id"])
	if _, err := f.a.DB.Exec("UPDATE ts_bot_groups SET inviter_id=? WHERE id=?", f.from["id"], id); err != nil {
		t.Fatal(err)
	}
	if err := f.a.groupAutoReplyCommand(ctx, f.message(), integer(f.bot["id"]), "add 帮助 | 回复"); err == nil {
		t.Fatal("ordinary member inviter modified keyword reply rules")
	}
	if count, _ := cCount(f.a.DB, "SELECT COUNT(*) FROM ts_bot_group_reply_rules WHERE group_id=?", id); count != 0 {
		t.Fatal("unauthorized command wrote a rule")
	}
	transport := f.a.TelegramCall
	f.a.TelegramCall = func(ctx context.Context, method string, params Row) (Row, error) {
		if method == "getChatMember" && integer(params["user_id"]) == integer(f.from["id"]) {
			return Row{"status": "administrator"}, nil
		}
		return transport(ctx, method, params)
	}
	if err := f.a.groupAutoReplyCommand(ctx, f.message(), integer(f.bot["id"]), "add 帮助 | 请看置顶消息"); err != nil {
		t.Fatal(err)
	}
	rules, err := query(f.a.DB, "SELECT * FROM ts_bot_group_reply_rules WHERE group_id=?", id)
	if err != nil || len(rules) != 1 || str(rules[0]["match_mode"]) != "fuzzy" {
		t.Fatal("administrator could not create a default fuzzy rule", rules, err)
	}
	if err := f.a.deleteGroupReply(id+1, integer(rules[0]["id"]), 0, 0); err == nil {
		t.Fatal("foreign group deleted a keyword rule")
	}
	if _, err := f.a.saveGroupReply(id, 0, 0, 0, Row{"keyword": " 帮助 ", "content": "重复"}); err == nil || !strings.Contains(err.Error(), "已有") {
		t.Fatal("duplicate normalized keyword was accepted", err)
	}
	for i := 0; i < groupReplyRuleLimit-2; i++ {
		if _, err := f.a.saveGroupReply(id, 0, 0, 0, Row{"keyword": fmt.Sprintf("并发额度%d", i), "content": "回复"}); err != nil {
			t.Fatal(err)
		}
	}
	var success atomic.Int64
	var wait sync.WaitGroup
	for i := range 4 {
		wait.Add(1)
		go func(n int) {
			defer wait.Done()
			if _, err := f.a.saveGroupReply(id, 0, 0, 0, Row{"keyword": fmt.Sprintf("争抢最后额度%d", n), "content": "回复"}); err == nil {
				success.Add(1)
			}
		}(i)
	}
	wait.Wait()
	if success.Load() != 1 {
		t.Fatal("concurrent creators exceeded per-group rule bound", success.Load())
	}
	if _, err := f.a.DB.Exec(`INSERT INTO ts_bot_group_reply_deliveries
		(bot_id,chat_id,message_id,rule_id,state,created_at,updated_at,expires_at)
		VALUES(?,?,8999,?,'sent',?,?,?)`, f.bot["id"], f.chat["id"], rules[0]["id"], now(), now(), cDate(time.Now().Add(-time.Hour))); err != nil {
		t.Fatal(err)
	}
	if err := f.a.GroupKeywordReplyMaintenanceOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := cCount(f.a.DB, "SELECT COUNT(*) FROM ts_bot_group_reply_deliveries WHERE bot_id=? AND chat_id=? AND message_id=8999", f.bot["id"], f.chat["id"]); err != nil || n != 0 {
		t.Fatal("expired idempotency receipt cleanup failed", n, err)
	}
}
