package app

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

func channelNoticeDatabaseFixture(t *testing.T) (*App, Row) {
	t.Helper()
	a := channelFixtureApp(t)
	channelFixtureUpdate(t, a, channelFixtureMessage(123, Row{"text": "已收录的原始频道帖子"}), 10001, false)
	post := channelFixturePost(t, a, 123)
	return a, post
}

func channelNoticeFixtureReady(t *testing.T, a *App, post Row, changes Row) {
	t.Helper()
	changes = catalogMerge(Row{"next_attempt_at": int64(0), "lease_until": int64(0)}, changes)
	if err := catalogUpdate(a.DB, "bot_channel_posts", integer(post["id"]), changes); err != nil {
		t.Fatal(err)
	}
	if _, err := a.DB.Exec("UPDATE ts_bot_channels SET next_action_at=0 WHERE bot_id=? AND chat_id=?", post["bot_id"], post["chat_id"]); err != nil {
		t.Fatal(err)
	}
}

func channelNoticeFixtureOnce(t *testing.T, a *App) {
	t.Helper()
	if err := a.ChannelNoticesOnce(context.Background(), channelFixtureBotID); err != nil {
		t.Fatal(err)
	}
}

func TestChannelNoticeLifecycleMySQL(t *testing.T) {
	a, post := channelNoticeDatabaseFixture(t)
	calls := []Row{}
	a.TelegramCall = func(_ context.Context, method string, params Row) (Row, error) {
		calls = append(calls, Row{"method": method, "params": params})
		if integer(params["chat_id"]) != channelFixtureChatID {
			return nil, errors.New("wrong channel")
		}
		switch method {
		case "sendMessage":
			return Row{"message_id": int64(901)}, nil
		case "editMessageText":
			return Row{"message_id": int64(901)}, nil
		case "deleteMessage":
			return Row{"ok": true}, nil
		default:
			return nil, fmt.Errorf("unexpected Telegram method %s", method)
		}
	}
	before := time.Now().UnixMilli()
	channelNoticeFixtureOnce(t, a)
	after := channelFixturePost(t, a, 123)
	if str(after["notice_state"]) != "countdown" || integer(after["notice_message_id"]) != 901 ||
		integer(after["notice_delete_at"]) < before+5000 || integer(after["notice_delete_at"]) > time.Now().UnixMilli()+5000 {
		t.Fatalf("successful send did not retain a five-second deadline: %v", after)
	}
	if len(calls) != 1 {
		t.Fatalf("expected one send, got %v", calls)
	}
	params := object(calls[0]["params"])
	if str(calls[0]["method"]) != "sendMessage" || str(params["text"]) != "该帖子已收录，消息将在5秒后自动删除！" ||
		!boolean(params["disable_notification"]) || integer(object(params["reply_parameters"])["message_id"]) != 123 ||
		!boolean(object(params["reply_parameters"])["allow_sending_without_reply"]) {
		t.Fatalf("initial receipt has incorrect contents: %v", calls[0])
	}
	channelNoticeFixtureReady(t, a, post, Row{"notice_delete_at": time.Now().UnixMilli() + 2400})
	channelNoticeFixtureOnce(t, a)
	if len(calls) != 2 || str(calls[1]["method"]) != "editMessageText" ||
		integer(object(calls[1]["params"])["message_id"]) != 901 ||
		str(object(calls[1]["params"])["text"]) != "该帖子已收录，消息将在3秒后自动删除！" {
		t.Fatalf("countdown did not edit the existing receipt: %v", calls)
	}
	// A fresh App has no in-memory timers, but must still finish the persisted
	// deletion even if the operator disabled this channel after sending.
	if _, err := a.DB.Exec("UPDATE ts_bot_channels SET enabled=0 WHERE bot_id=? AND chat_id=?", channelFixtureBotID, channelFixtureChatID); err != nil {
		t.Fatal(err)
	}
	channelNoticeFixtureReady(t, a, post, Row{"notice_delete_at": time.Now().UnixMilli() - 1})
	restarted := &App{DB: a.DB, Root: a.Root, TelegramCall: a.TelegramCall}
	channelNoticeFixtureOnce(t, restarted)
	after = channelFixturePost(t, a, 123)
	if len(calls) != 3 || str(calls[2]["method"]) != "deleteMessage" ||
		integer(object(calls[2]["params"])["message_id"]) != 901 || str(after["notice_state"]) != "done" {
		t.Fatalf("restart did not delete only the tracked receipt: %v, %v", calls, after)
	}
	channelNoticeFixtureOnce(t, restarted)
	if len(calls) != 3 {
		t.Fatal("terminal receipt was operated on again")
	}
	for _, call := range calls {
		if str(call["method"]) != "sendMessage" && integer(object(call["params"])["message_id"]) == 123 {
			t.Fatal("an edit/delete was sent against the original post")
		}
	}
}

func TestChannelNoticeFailureRecoveryMySQL(t *testing.T) {
	t.Run("flood waits postpone operations without extending deletion deadline", func(t *testing.T) {
		a, post := channelNoticeDatabaseFixture(t)
		calls := 0
		a.TelegramCall = func(context.Context, string, Row) (Row, error) {
			calls++
			return nil, &TelegramError{Code: 429, Description: "Too Many Requests", RetryAfter: 30}
		}
		deadline := time.Now().UnixMilli() - 1
		channelNoticeFixtureReady(t, a, post, Row{"notice_state": "countdown", "notice_message_id": 901, "notice_delete_at": deadline})
		start := time.Now().UnixMilli()
		channelNoticeFixtureOnce(t, a)
		after := channelFixturePost(t, a, 123)
		if calls != 1 || str(after["notice_state"]) != "countdown" || integer(after["next_attempt_at"]) < start+30000 ||
			integer(after["notice_delete_at"]) != deadline {
			t.Fatalf("429 did not preserve the deadline and schedule delayed retry: %v", after)
		}
		channelNoticeFixtureOnce(t, a)
		if calls != 1 {
			t.Fatal("worker retried during the flood wait")
		}
		a.TelegramCall = func(_ context.Context, method string, params Row) (Row, error) {
			calls++
			if method != "deleteMessage" || integer(params["message_id"]) != 901 {
				return nil, errors.New("retry targeted an incorrect method/message")
			}
			return Row{"ok": true}, nil
		}
		channelNoticeFixtureReady(t, a, post, nil)
		channelNoticeFixtureOnce(t, a)
		if calls != 2 || str(channelFixturePost(t, a, 123)["notice_state"]) != "done" {
			t.Fatal("delayed deletion did not recover")
		}
	})

	t.Run("ambiguous send and abandoned sending lease never resend", func(t *testing.T) {
		a, post := channelNoticeDatabaseFixture(t)
		calls := 0
		a.TelegramCall = func(context.Context, string, Row) (Row, error) {
			calls++
			return nil, errors.New("connection lost after request write")
		}
		channelNoticeFixtureOnce(t, a)
		after := channelFixturePost(t, a, 123)
		if calls != 1 || str(after["notice_state"]) != "uncertain" || integer(after["notice_message_id"]) != 0 {
			t.Fatalf("ambiguous send was not quarantined: %v", after)
		}
		channelNoticeFixtureReady(t, a, post, nil)
		channelNoticeFixtureOnce(t, a)
		if calls != 1 {
			t.Fatal("unknown delivery was retried")
		}
		channelNoticeFixtureReady(t, a, post, Row{"notice_state": "sending"})
		channelNoticeFixtureOnce(t, a)
		if calls != 1 || str(channelFixturePost(t, a, 123)["notice_state"]) != "uncertain" {
			t.Fatal("abandoned send lease was blindly replayed")
		}
	})

	t.Run("corrupt tracking cannot operate on original post", func(t *testing.T) {
		a, post := channelNoticeDatabaseFixture(t)
		calls := 0
		a.TelegramCall = func(context.Context, string, Row) (Row, error) {
			calls++
			return Row{"ok": true}, nil
		}
		channelNoticeFixtureReady(t, a, post, Row{"notice_state": "countdown", "notice_message_id": 123, "notice_delete_at": time.Now().UnixMilli() - 1})
		channelNoticeFixtureOnce(t, a)
		if calls != 0 || str(channelFixturePost(t, a, 123)["notice_state"]) != "failed" {
			t.Fatal("unsafe original message ID reached Telegram")
		}
	})

	t.Run("uneditable notice can still be deleted", func(t *testing.T) {
		a, post := channelNoticeDatabaseFixture(t)
		calls := []string{}
		a.TelegramCall = func(_ context.Context, method string, params Row) (Row, error) {
			calls = append(calls, method)
			if integer(params["message_id"]) != 901 {
				return nil, errors.New("wrong message ID")
			}
			if method == "editMessageText" {
				return nil, &TelegramError{Code: 400, Description: "message can't be edited"}
			}
			return Row{"ok": true}, nil
		}
		deadline := time.Now().UnixMilli() + 2400
		channelNoticeFixtureReady(t, a, post, Row{"notice_state": "countdown", "notice_message_id": 901, "notice_delete_at": deadline})
		channelNoticeFixtureOnce(t, a)
		after := channelFixturePost(t, a, 123)
		if len(calls) != 1 || str(after["notice_state"]) != "countdown" || integer(after["notice_delete_at"]) != deadline {
			t.Fatalf("edit rejection lost the cleanup: %v", after)
		}
		channelNoticeFixtureReady(t, a, post, Row{"notice_delete_at": time.Now().UnixMilli() - 1})
		channelNoticeFixtureOnce(t, a)
		if len(calls) != 2 || calls[1] != "deleteMessage" || str(channelFixturePost(t, a, 123)["notice_state"]) != "done" {
			t.Fatal("rejected edit prevented deleting the notice")
		}
	})

	t.Run("stale and moderated pending notices are skipped", func(t *testing.T) {
		a, post := channelNoticeDatabaseFixture(t)
		calls := 0
		a.TelegramCall = func(context.Context, string, Row) (Row, error) {
			calls++
			return Row{"message_id": 901}, nil
		}
		channelNoticeFixtureReady(t, a, post, Row{"created_at": future(-3 * time.Minute)})
		channelNoticeFixtureOnce(t, a)
		if calls != 0 || str(channelFixturePost(t, a, 123)["notice_state"]) != "skipped" {
			t.Fatal("old notice was sent after a prolonged restart")
		}
		channelNoticeFixtureReady(t, a, post, Row{"notice_state": "pending", "created_at": now()})
		if _, err := a.DB.Exec("UPDATE ts_resources SET status='blocked' WHERE id=?", post["resource_id"]); err != nil {
			t.Fatal(err)
		}
		channelNoticeFixtureOnce(t, a)
		if calls != 0 || str(channelFixturePost(t, a, 123)["notice_state"]) != "skipped" {
			t.Fatal("moderated resource received a success notice")
		}
	})
}

func TestChannelNoticeConcurrentClaimsMySQL(t *testing.T) {
	a, _ := channelNoticeDatabaseFixture(t)
	var mu sync.Mutex
	calls := 0
	a.TelegramCall = func(_ context.Context, method string, params Row) (Row, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		if method != "sendMessage" {
			return nil, fmt.Errorf("unexpected method %s", method)
		}
		return Row{"message_id": 901}, nil
	}
	var workers sync.WaitGroup
	failures := make(chan error, 2)
	for range 2 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			failures <- a.ChannelNoticesOnce(context.Background(), channelFixtureBotID)
		}()
	}
	workers.Wait()
	close(failures)
	for err := range failures {
		if err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 1 || str(channelFixturePost(t, a, 123)["notice_state"]) != "countdown" {
		t.Fatal("two schedulers delivered duplicate notifications")
	}
}

func TestChannelNoticeLeaseRecoveryMySQL(t *testing.T) {
	t.Run("cancelled preflight releases an unsent job for retry", func(t *testing.T) {
		a, post := channelNoticeDatabaseFixture(t)
		calls := 0
		a.TelegramCall = func(context.Context, string, Row) (Row, error) {
			calls++
			return Row{"message_id": 901}, nil
		}
		claimed, err := a.claimChannelNotice(context.Background(), channelFixtureBotID, integer(post["id"]))
		if err != nil || claimed == nil || str(claimed["notice_state"]) != "sending" {
			t.Fatalf("could not claim a pending notice: %v, %v", claimed, err)
		}
		cancelled, cancel := context.WithCancel(context.Background())
		cancel()
		if err := a.deliverChannelNotice(cancelled, claimed); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled preflight returned %v", err)
		}
		after := channelFixturePost(t, a, 123)
		if calls != 0 || str(after["notice_state"]) != "pending" || integer(after["lease_until"]) != 0 {
			t.Fatalf("unsent cancelled claim became ambiguous or remained locked: %v", after)
		}
		channelNoticeFixtureReady(t, a, post, nil)
		channelNoticeFixtureOnce(t, a)
		if calls != 1 || str(channelFixturePost(t, a, 123)["notice_state"]) != "countdown" {
			t.Fatal("released unsent notification could not be retried")
		}
	})

	t.Run("stale claim owners cannot issue Telegram requests", func(t *testing.T) {
		a, post := channelNoticeDatabaseFixture(t)
		calls := 0
		a.TelegramCall = func(context.Context, string, Row) (Row, error) {
			calls++
			return Row{"message_id": 901}, nil
		}
		claimed, err := a.claimChannelNotice(context.Background(), channelFixtureBotID, integer(post["id"]))
		if err != nil || claimed == nil {
			t.Fatalf("could not claim pending notice: %v", err)
		}
		newLease := integer(claimed["lease_until"]) + 1000
		if _, err := a.DB.Exec("UPDATE ts_bot_channel_posts SET lease_until=? WHERE id=?", newLease, post["id"]); err != nil {
			t.Fatal(err)
		}
		_ = a.deliverChannelNotice(context.Background(), claimed)
		after := channelFixturePost(t, a, 123)
		if calls != 0 || integer(after["lease_until"]) != newLease || str(after["notice_state"]) != "sending" {
			t.Fatal("stale lease owner sent or modified another claim", after)
		}
		// Expiring the same lease must also prevent the former holder from
		// issuing a late request that could create a second untracked message.
		expiredLease := time.Now().UnixMilli() - 1
		if _, err := a.DB.Exec("UPDATE ts_bot_channel_posts SET lease_until=? WHERE id=?", expiredLease, post["id"]); err != nil {
			t.Fatal(err)
		}
		claimed["lease_until"] = expiredLease
		_ = a.deliverChannelNotice(context.Background(), claimed)
		if calls != 0 {
			t.Fatal("expired lease owner issued a Telegram request")
		}
	})

	t.Run("confirmed send ID survives a lease compare-and-swap conflict", func(t *testing.T) {
		a, post := channelNoticeDatabaseFixture(t)
		calls := []string{}
		a.TelegramCall = func(_ context.Context, method string, params Row) (Row, error) {
			calls = append(calls, method)
			if method == "sendMessage" {
				// Model another recovery sweep discovering an expired send
				// while Telegram's successful response is in flight.
				_, err := a.DB.Exec("UPDATE ts_bot_channel_posts SET notice_state='uncertain',lease_until=0 WHERE id=?", post["id"])
				if err != nil {
					return nil, err
				}
				return Row{"message_id": 901}, nil
			}
			if method != "deleteMessage" || integer(params["message_id"]) != 901 {
				return nil, errors.New("cleanup targeted an unexpected message")
			}
			return Row{"ok": true}, nil
		}
		claimed, err := a.claimChannelNotice(context.Background(), channelFixtureBotID, integer(post["id"]))
		if err != nil || claimed == nil {
			t.Fatalf("could not claim pending notice: %v", err)
		}
		if err := a.deliverChannelNotice(context.Background(), claimed); err != nil {
			t.Fatal(err)
		}
		after := channelFixturePost(t, a, 123)
		if len(calls) != 1 || str(after["notice_state"]) != "countdown" ||
			integer(after["notice_message_id"]) != 901 || integer(after["notice_delete_at"]) <= time.Now().UnixMilli() {
			t.Fatalf("successful response lost its cleanup ID after a CAS conflict: %v", after)
		}
		channelNoticeFixtureReady(t, a, post, Row{"notice_delete_at": time.Now().UnixMilli() - 1})
		channelNoticeFixtureOnce(t, a)
		if len(calls) != 2 || calls[1] != "deleteMessage" || str(channelFixturePost(t, a, 123)["notice_state"]) != "done" {
			t.Fatal("reconciled successful send could not be cleaned up")
		}
	})
}
