package app

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestBotTransientCleanupIdentityGuards(t *testing.T) {
	valid := Row{"bot_id": int64(1), "chat_id": int64(-2), "message_id": int64(11), "source_message_id": int64(10)}
	for _, fields := range []Row{
		{"bot_id": int64(0)}, {"chat_id": int64(1)}, {"chat_id": int64(0)},
		{"message_id": int64(0)}, {"source_message_id": int64(0)}, {"source_message_id": int64(11)},
	} {
		row := catalogMerge(valid, fields)
		if _, err := botTransientDeleteParams(row); err == nil {
			t.Fatalf("unsafe deletion identity accepted: %#v", row)
		}
		a := &App{}
		if err := a.queueBotTransientCleanup(context.Background(), integer(row["bot_id"]), integer(row["chat_id"]),
			integer(row["message_id"]), integer(row["source_message_id"]), 10*time.Second); err == nil {
			t.Fatalf("unsafe identity reached the database: %#v", row)
		}
	}
	a := &App{}
	for _, delay := range []time.Duration{-time.Second, 47 * time.Hour} {
		if err := a.queueBotTransientCleanup(context.Background(), 1, -2, 11, 10, delay); err == nil {
			t.Fatal("invalid cleanup delay accepted", delay)
		}
	}
	params, err := botTransientDeleteParams(valid)
	if err != nil || integer(params["chat_id"]) != -2 || integer(params["message_id"]) != 11 {
		t.Fatal("valid deletion identity changed", params, err)
	}
}

func transientCleanupFixture(t *testing.T) *App {
	t.Helper()
	a := newCatalogKeywordSearchFixture(t)
	a.TelegramCall = func(context.Context, string, Row) (Row, error) {
		return nil, errors.New("unexpected Telegram call")
	}
	return a
}

func transientCleanupQueue(t *testing.T, a *App, messageID int64) Row {
	t.Helper()
	if err := a.queueBotTransientCleanup(context.Background(), channelFixtureBotID, channelFixtureChatID, messageID, 100, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	return transientCleanupRead(t, a, messageID)
}

func transientCleanupRead(t *testing.T, a *App, messageID int64) Row {
	t.Helper()
	row, err := one(a.DB, "SELECT * FROM ts_bot_transient_messages WHERE bot_id=? AND chat_id=? AND message_id=?",
		channelFixtureBotID, channelFixtureChatID, messageID)
	if err != nil || row == nil {
		t.Fatalf("cleanup %d missing: %v", messageID, err)
	}
	return row
}

func transientCleanupReady(t *testing.T, a *App) {
	t.Helper()
	if _, err := a.DB.Exec(`UPDATE ts_bot_transient_messages
		SET due_at=0,next_attempt_at=0 WHERE bot_id=?`, channelFixtureBotID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.DB.Exec(`UPDATE ts_bot_transient_cleanup_gates
		SET next_claim_at=0,blocked_until=0 WHERE bot_id=?`, channelFixtureBotID); err != nil {
		t.Fatal(err)
	}
}

func TestBotTransientCleanupDeadlineAndRestartMySQL(t *testing.T) {
	a := transientCleanupFixture(t)
	start := time.Now().UnixMilli()
	queued := transientCleanupQueue(t, a, 901)
	if due := integer(queued["due_at"]); due < start+10000 || due > time.Now().UnixMilli()+10000 {
		t.Fatalf("ten-second deadline not retained: %#v", queued)
	}
	if integer(queued["expires_at"]) < start+(47*time.Hour).Milliseconds() {
		t.Fatal("cleanup expiry does not leave Telegram's deletion margin")
	}
	// A duplicate update keeps the original deadline and deletion target.
	transientCleanupQueue(t, a, 901)
	again := transientCleanupRead(t, a, 901)
	if encode(again) != encode(queued) {
		t.Fatal("replayed command extended or replaced the cleanup")
	}
	var calls atomic.Int64
	send := func(_ context.Context, method string, params Row) (Row, error) {
		calls.Add(1)
		if method != "deleteMessage" || integer(params["chat_id"]) != channelFixtureChatID || integer(params["message_id"]) != 901 {
			return nil, fmt.Errorf("unexpected deletion target: %s %#v", method, params)
		}
		return Row{"ok": true}, nil
	}
	a.TelegramCall = send
	if err := a.BotTransientCleanupOnce(context.Background(), channelFixtureBotID); err != nil || calls.Load() != 0 {
		t.Fatal("cleanup ran before its deadline", err, calls.Load())
	}
	transientCleanupReady(t, a)
	restarted := &App{DB: a.DB, Root: a.Root, TelegramCall: send}
	if err := restarted.BotTransientCleanupOnce(context.Background(), channelFixtureBotID); err != nil {
		t.Fatal(err)
	}
	after := transientCleanupRead(t, a, 901)
	if calls.Load() != 1 || str(after["state"]) != "done" || integer(after["source_message_id"]) != 100 ||
		integer(after["lease_until"]) != 0 || str(after["lease_token"]) != "" {
		t.Fatalf("restart did not clean only its retained bot receipt: %#v calls=%d", after, calls.Load())
	}
	if err := restarted.BotTransientCleanupOnce(context.Background(), channelFixtureBotID); err != nil || calls.Load() != 1 {
		t.Fatal("completed cleanup was delivered again", err)
	}
}

func TestBotTransientCleanupLeaseFencingAndCorruptTargetMySQL(t *testing.T) {
	a := transientCleanupFixture(t)
	transientCleanupQueue(t, a, 901)
	transientCleanupReady(t, a)
	first, err := a.claimBotTransientCleanup(context.Background(), channelFixtureBotID)
	if err != nil || len(first) != 1 {
		t.Fatal("initial cleanup lease missing", first, err)
	}
	transientCleanupReady(t, a)
	if second, err := a.claimBotTransientCleanup(context.Background(), channelFixtureBotID); err != nil || len(second) != 0 {
		t.Fatal("live cleanup lease claimed again", second, err)
	}
	if _, err := a.DB.Exec("UPDATE ts_bot_transient_messages SET lease_until=1 WHERE id=?", first[0]["id"]); err != nil {
		t.Fatal(err)
	}
	second, err := a.claimBotTransientCleanup(context.Background(), channelFixtureBotID)
	if err != nil || len(second) != 1 || str(second[0]["lease_token"]) == str(first[0]["lease_token"]) {
		t.Fatal("expired lease was not recovered with a new token", second, err)
	}
	var calls atomic.Int64
	a.TelegramCall = func(context.Context, string, Row) (Row, error) {
		calls.Add(1)
		return Row{"ok": true}, nil
	}
	if err := a.deliverBotTransientCleanup(context.Background(), first[0]); !errors.Is(err, errBotTransientLeaseLost) || calls.Load() != 0 {
		t.Fatal("stale process operated on a replacement lease", err)
	}
	if err := a.saveBotTransientCleanup(context.Background(), first[0], "done", "", 0, false); !errors.Is(err, errBotTransientLeaseLost) {
		t.Fatal("stale result overwrote a replacement lease", err)
	}
	// Corruption after claiming is checked against both identities immediately
	// before the API call; the original command is never a fallback target.
	if _, err := a.DB.Exec("UPDATE ts_bot_transient_messages SET message_id=source_message_id WHERE id=?", second[0]["id"]); err != nil {
		t.Fatal(err)
	}
	if err := a.deliverBotTransientCleanup(context.Background(), second[0]); err != nil || calls.Load() != 0 {
		t.Fatal("altered identity was sent to Telegram", err)
	}
	after := transientCleanupRead(t, a, 100)
	if str(after["state"]) != "failed" {
		t.Fatal("corrupt deletion was not terminal", after)
	}
}

func TestBotTransientCleanupConcurrentClaimAndBotIsolationMySQL(t *testing.T) {
	a := transientCleanupFixture(t)
	transientCleanupQueue(t, a, 901)
	transientCleanupReady(t, a)
	var calls atomic.Int64
	a.TelegramCall = func(_ context.Context, method string, params Row) (Row, error) {
		calls.Add(1)
		if method != "deleteMessage" || integer(params["message_id"]) != 901 {
			return nil, errors.New("unexpected deletion")
		}
		return Row{"ok": true}, nil
	}
	if err := a.BotTransientCleanupOnce(context.Background(), channelFixtureBotID+1); err != nil || calls.Load() != 0 {
		t.Fatal("another bot processed the queued message", err)
	}
	var wg sync.WaitGroup
	failures := make(chan error, 12)
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := a.BotTransientCleanupOnce(context.Background(), channelFixtureBotID); err != nil {
				failures <- err
			}
		}()
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		t.Error(err)
	}
	if calls.Load() != 1 || str(transientCleanupRead(t, a, 901)["state"]) != "done" {
		t.Fatal("parallel schedulers duplicated deletion", calls.Load())
	}
}

func TestBotTransientCleanupFloodAndNetworkRetriesMySQL(t *testing.T) {
	for _, issue := range []struct {
		name string
		err  error
	}{
		{"flood", &TelegramError{Code: 429, RetryAfter: 30, Description: "fixture flood wait"}},
		{"network", errors.New("fixture connection reset")},
	} {
		t.Run(issue.name, func(t *testing.T) {
			a := transientCleanupFixture(t)
			transientCleanupQueue(t, a, 901)
			transientCleanupReady(t, a)
			var calls atomic.Int64
			a.TelegramCall = func(context.Context, string, Row) (Row, error) {
				calls.Add(1)
				return nil, issue.err
			}
			start := time.Now().UnixMilli()
			if err := a.BotTransientCleanupOnce(context.Background(), channelFixtureBotID); err != nil {
				t.Fatal(err)
			}
			after := transientCleanupRead(t, a, 901)
			if str(after["state"]) != "pending" || integer(after["attempts"]) != 1 ||
				integer(after["next_attempt_at"]) < start+2000 || str(after["lease_token"]) != "" {
				t.Fatalf("retry metadata not durable: %#v", after)
			}
			if err := a.BotTransientCleanupOnce(context.Background(), channelFixtureBotID); err != nil || calls.Load() != 1 {
				t.Fatal("failed deletion retried without waiting", err, calls.Load())
			}
			if issue.name == "flood" {
				// A newly scheduled receipt must honor the same persisted
				// bot-wide flood gate, not just old task timestamps.
				if err := a.queueBotTransientCleanup(context.Background(), channelFixtureBotID, channelFixtureChatID, 902, 100, 0); err != nil {
					t.Fatal(err)
				}
				if err := a.BotTransientCleanupOnce(context.Background(), channelFixtureBotID); err != nil || calls.Load() != 1 {
					t.Fatal("new receipt bypassed the flood gate", err)
				}
				gate, err := one(a.DB, "SELECT blocked_until FROM ts_bot_transient_cleanup_gates WHERE bot_id=?", channelFixtureBotID)
				if err != nil || integer(gate["blocked_until"]) < start+30000 {
					t.Fatal("Telegram RetryAfter was not retained", gate, err)
				}
			}
			a.TelegramCall = func(context.Context, string, Row) (Row, error) {
				calls.Add(1)
				return nil, &TelegramError{Code: 400, Description: "Bad Request: message to delete not found"}
			}
			transientCleanupReady(t, a)
			if err := a.BotTransientCleanupOnce(context.Background(), channelFixtureBotID); err != nil {
				t.Fatal(err)
			}
			if after := transientCleanupRead(t, a, 901); str(after["state"]) != "done" {
				t.Fatal("already deleted receipt did not complete", after)
			}
		})
	}
}

func TestBotTransientCleanupBoundedBatchAndExpiryMySQL(t *testing.T) {
	a := transientCleanupFixture(t)
	for i := int64(0); i < 18; i++ {
		transientCleanupQueue(t, a, 901+i)
	}
	transientCleanupReady(t, a)
	var calls atomic.Int64
	a.TelegramCall = func(context.Context, string, Row) (Row, error) {
		calls.Add(1)
		return Row{"ok": true}, nil
	}
	if err := a.BotTransientCleanupOnce(context.Background(), channelFixtureBotID); err != nil || calls.Load() != botTransientBatch {
		t.Fatal("batch did not respect the bounded worker capacity", err, calls.Load())
	}
	if err := a.BotTransientCleanupOnce(context.Background(), channelFixtureBotID); err != nil || calls.Load() != botTransientBatch {
		t.Fatal("a second scheduler bypassed the shared batch gate", err, calls.Load())
	}
	// Old receipts are never attempted after the conservative 47-hour expiry.
	if _, err := a.DB.Exec("UPDATE ts_bot_transient_messages SET expires_at=1 WHERE state='pending'"); err != nil {
		t.Fatal(err)
	}
	transientCleanupReady(t, a)
	if err := a.BotTransientCleanupOnce(context.Background(), channelFixtureBotID); err != nil || calls.Load() != botTransientBatch {
		t.Fatal("expired receipts reached Telegram", err, calls.Load())
	}
	if count, err := cCount(a.DB, "SELECT COUNT(*) FROM ts_bot_transient_messages WHERE state='pending'"); err != nil || count != 0 {
		t.Fatal("expired queue rows were not pruned", count, err)
	}
}

func TestBotTransientCleanupPermanentFailureAndRetryLimitMySQL(t *testing.T) {
	for _, issue := range []struct {
		name     string
		attempts int64
		err      error
	}{
		{"permission", 0, &TelegramError{Code: 403, Description: "Forbidden: bot was kicked"}},
		{"retry_limit", botTransientMaxAttempts - 1, errors.New("fixture connection reset")},
	} {
		t.Run(issue.name, func(t *testing.T) {
			a := transientCleanupFixture(t)
			post := transientCleanupQueue(t, a, 901)
			if _, err := a.DB.Exec("UPDATE ts_bot_transient_messages SET attempts=? WHERE id=?", issue.attempts, post["id"]); err != nil {
				t.Fatal(err)
			}
			transientCleanupReady(t, a)
			var calls atomic.Int64
			a.TelegramCall = func(context.Context, string, Row) (Row, error) {
				calls.Add(1)
				return nil, issue.err
			}
			if err := a.BotTransientCleanupOnce(context.Background(), channelFixtureBotID); err != nil {
				t.Fatal(err)
			}
			row := transientCleanupRead(t, a, 901)
			if str(row["state"]) != "failed" || integer(row["attempts"]) != issue.attempts+1 {
				t.Fatal("terminal cleanup failure not retained", row)
			}
			transientCleanupReady(t, a)
			if err := a.BotTransientCleanupOnce(context.Background(), channelFixtureBotID); err != nil || calls.Load() != 1 {
				t.Fatal("terminal cleanup error retried indefinitely", err, calls.Load())
			}
		})
	}
}
