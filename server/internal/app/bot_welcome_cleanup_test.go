package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

type welcomeCleanupFixture struct {
	a         *App
	bot, chat Row
	user      Row
	calls     []Row
	sendError error
	onSend    func()
}

func newWelcomeCleanupFixture(t *testing.T) *welcomeCleanupFixture {
	t.Helper()
	a := newCatalogKeywordSearchFixture(t)
	a.Root = t.TempDir()
	f := &welcomeCleanupFixture{
		a: a, bot: Row{"id": channelFixtureBotID, "username": "welcome_fixture_bot", "is_bot": true},
		chat: Row{"id": channelFixtureChatID, "type": "supergroup", "title": "欢迎清理夹具"},
		user: Row{"id": int64(1234567), "first_name": "新成员"},
	}
	token := str(channelFixtureBotID) + ":fixture-token"
	version := hash(token)
	encrypted, err := seal(a.Root, ".bot-token.key", token, "telegram_bot_credentials:"+version)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.DB.Exec("INSERT INTO ts_settings(name,value) VALUES('telegram_bot_credentials',?)",
		encode(Row{"encrypted": encrypted, "version": version, "bot": f.bot})); err != nil {
		t.Fatal(err)
	}
	if _, err = a.rememberSecurityGroup(integer(f.bot["id"]), f.chat, 0); err != nil {
		t.Fatal(err)
	}
	a.TelegramCall = func(_ context.Context, method string, params Row) (Row, error) {
		f.calls = append(f.calls, Row{"method": method, "params": decode(encode(params))})
		switch method {
		case "getChatMember":
			if integer(params["user_id"]) == integer(f.bot["id"]) {
				return Row{"status": "administrator", "can_restrict_members": true}, nil
			}
			return Row{"status": "member"}, nil
		case "getChatMemberCount":
			return Row{"ok": int64(572)}, nil
		case "restrictChatMember", "deleteMessage":
			return Row{"ok": true}, nil
		case "sendMessage":
			if f.onSend != nil {
				f.onSend()
			}
			return Row{"message_id": int64(901), "chat": f.chat, "from": f.bot}, f.sendError
		default:
			return nil, fmt.Errorf("unexpected Telegram method: %s", method)
		}
	}
	return f
}

func (f *welcomeCleanupFixture) join(ctx context.Context, service bool) error {
	if service {
		_, err := f.a.GroupServiceMessage(ctx, Row{
			"chat": f.chat, "date": int64(1700000000), "_update_id": int64(55),
			"message_id": int64(100), "new_chat_members": []Row{f.user},
		}, integer(f.bot["id"]))
		return err
	}
	return f.a.GroupMemberEvent(ctx, Row{
		"chat": f.chat, "date": int64(1700000000), "_update_id": int64(54),
		"old_chat_member": Row{"status": "left", "user": f.user},
		"new_chat_member": Row{"status": "member", "user": f.user},
	}, integer(f.bot["id"]))
}

func (f *welcomeCleanupFixture) count(method string) int {
	n := 0
	for _, call := range f.calls {
		if str(call["method"]) == method {
			n++
		}
	}
	return n
}

func TestBotWelcomeCleanupPairedIdentity(t *testing.T) {
	valid := Row{"bot_id": int64(1), "chat_id": int64(-2), "message_id": int64(11), "source_message_id": int64(-11)}
	if params, err := botTransientDeleteParams(valid); err != nil || integer(params["message_id"]) != 11 {
		t.Fatal("paired bot welcome marker rejected", params, err)
	}
	for _, source := range []int64{0, -1, -10, -12, -9223372036854775808} {
		if _, err := botTransientDeleteParams(catalogMerge(valid, Row{"source_message_id": source})); err == nil {
			t.Fatal("unpaired welcome marker accepted", source)
		}
	}
	// The command-reply API must never accept a welcome marker or no source.
	if err := (&App{}).queueBotTransientCleanup(context.Background(), 1, -2, 11, -11, 5*time.Second); err == nil {
		t.Fatal("command cleanup API accepted a welcome-only marker")
	}
}

func TestBotWelcomeCleanupFiveSecondsAndDedupeMySQL(t *testing.T) {
	for _, service := range []bool{false, true} {
		t.Run(fmt.Sprintf("service=%t", service), func(t *testing.T) {
			f := newWelcomeCleanupFixture(t)
			before := time.Now().UnixMilli()
			if err := f.join(context.Background(), service); err != nil {
				t.Fatal(err)
			}
			queued := transientCleanupRead(t, f.a, 901)
			if due := integer(queued["due_at"]); due < before+5000 || due > time.Now().UnixMilli()+5000 {
				t.Fatal("welcome was not scheduled for five seconds", queued)
			}
			if integer(queued["source_message_id"]) != -901 {
				t.Fatal("welcome did not carry its explicit bot receipt marker", queued)
			}
			join, err := one(f.a.DB, "SELECT state,welcome_message_id FROM ts_bot_join_challenges WHERE bot_id=? AND chat_id=?", f.bot["id"], f.chat["id"])
			if err != nil || str(join["state"]) != "welcomed" || integer(join["welcome_message_id"]) != 901 {
				t.Fatal("welcome receipt was not saved with cleanup", join, err)
			}
			// Both notification forms and retrying the same update keep one send
			// and preserve the original five-second deadline.
			for _, again := range []bool{service, !service} {
				if err = f.join(context.Background(), again); err != nil {
					t.Fatal(err)
				}
			}
			if f.count("sendMessage") != 1 || encode(transientCleanupRead(t, f.a, 901)) != encode(queued) {
				t.Fatal("duplicate membership notifications resent or extended welcome")
			}
			if err = f.a.BotTransientCleanupOnce(context.Background(), integer(f.bot["id"])); err != nil || f.count("deleteMessage") != 0 {
				t.Fatal("welcome was deleted before its deadline", err)
			}
			transientCleanupReady(t, f.a)
			// A fresh App represents a restarted worker using only persisted data.
			restarted := &App{DB: f.a.DB, Root: f.a.Root, TelegramCall: f.a.TelegramCall}
			if err = restarted.BotTransientCleanupOnce(context.Background(), integer(f.bot["id"])); err != nil {
				t.Fatal(err)
			}
			if f.count("deleteMessage") != 1 || str(transientCleanupRead(t, f.a, 901)["state"]) != "done" {
				t.Fatal("restarted worker did not clean welcome once", f.calls)
			}
			for _, call := range f.calls {
				if str(call["method"]) == "deleteMessage" {
					params := object(call["params"])
					if integer(params["message_id"]) != 901 || integer(params["chat_id"]) != integer(f.chat["id"]) {
						t.Fatal("cleanup targeted the service event or another message", params)
					}
				}
			}
		})
	}
}

func TestBotWelcomeCleanupPreservesVerificationMySQL(t *testing.T) {
	f := newWelcomeCleanupFixture(t)
	if _, err := f.a.DB.Exec("UPDATE ts_bot_groups SET join_verify_mode='button' WHERE bot_id=? AND chat_id=?", f.bot["id"], f.chat["id"]); err != nil {
		t.Fatal(err)
	}
	if err := f.join(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	count, err := cCount(f.a.DB, "SELECT COUNT(*) FROM ts_bot_transient_messages")
	if err != nil || count != 0 || f.count("sendMessage") != 1 || f.count("restrictChatMember") != 1 {
		t.Fatal("verification entry was scheduled for premature removal", count, err)
	}
	join, err := one(f.a.DB, "SELECT state,welcome_message_id FROM ts_bot_join_challenges WHERE bot_id=? AND chat_id=?", f.bot["id"], f.chat["id"])
	if err != nil || str(join["state"]) != "pending" || integer(join["welcome_message_id"]) != 901 {
		t.Fatal("verification state changed", join, err)
	}
}

func TestBotWelcomeWithSearchDisabledMySQL(t *testing.T) {
	f := newWelcomeCleanupFixture(t)
	if _, err := f.a.DB.Exec("UPDATE ts_bot_groups SET search_enabled=0 WHERE bot_id=? AND chat_id=?", f.bot["id"], f.chat["id"]); err != nil {
		t.Fatal(err)
	}
	if err := f.join(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	for _, call := range f.calls {
		if str(call["method"]) != "sendMessage" {
			continue
		}
		text := str(object(call["params"])["text"])
		if !strings.Contains(text, "欢迎") || strings.Contains(text, "关键词") || !strings.Contains(text, "572") {
			t.Fatal("search-disabled group welcome is misleading or missing member count", text)
		}
	}
	if f.count("sendMessage") != 1 {
		t.Fatal("search-disabled group lost its welcome")
	}
}

func TestBotWelcomeCleanupSendFailureNoTaskOrResendMySQL(t *testing.T) {
	f := newWelcomeCleanupFixture(t)
	f.sendError = errors.New("fixture send result uncertain")
	if err := f.join(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	f.sendError = nil
	if err := f.join(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	count, err := cCount(f.a.DB, "SELECT COUNT(*) FROM ts_bot_transient_messages")
	if err != nil || count != 0 || f.count("sendMessage") != 1 {
		t.Fatal("uncertain send created cleanup or was replayed", count, err)
	}
}

func TestBotWelcomeCleanupRetainsReceiptAfterCancellationMySQL(t *testing.T) {
	f := newWelcomeCleanupFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.onSend = cancel
	if err := f.join(ctx, false); err != nil {
		t.Fatal(err)
	}
	if integer(transientCleanupRead(t, f.a, 901)["source_message_id"]) != -901 {
		t.Fatal("cancelled update lost confirmed welcome cleanup")
	}
}

func TestBotWelcomeCleanupQueueFailureRollsBackReceiptMySQL(t *testing.T) {
	f := newWelcomeCleanupFixture(t)
	if _, err := f.a.DB.Exec("RENAME TABLE ts_bot_transient_messages TO fixture_hidden_cleanup"); err != nil {
		t.Fatal(err)
	}
	err := f.join(context.Background(), false)
	if err == nil {
		t.Fatal("missing cleanup table did not report transaction failure")
	}
	join, readErr := one(f.a.DB, "SELECT state,welcome_message_id FROM ts_bot_join_challenges WHERE bot_id=? AND chat_id=?", f.bot["id"], f.chat["id"])
	if readErr != nil || str(join["state"]) != "welcoming" || integer(join["welcome_message_id"]) != 0 {
		t.Fatal("cleanup enqueue failure partially committed the receipt", join, readErr)
	}
	if _, err = f.a.DB.Exec("RENAME TABLE fixture_hidden_cleanup TO ts_bot_transient_messages"); err != nil {
		t.Fatal(err)
	}
	if err = f.join(context.Background(), false); err != nil || f.count("sendMessage") != 1 {
		t.Fatal("store failure replay duplicated welcome", err, f.calls)
	}
}
