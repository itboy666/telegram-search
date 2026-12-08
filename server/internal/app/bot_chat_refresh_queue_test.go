package app

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

const chatRefreshFixtureBotID int64 = 9914556677

func chatRefreshFixtureChat(offset int64) Row {
	return Row{"id": -1009914556600 - offset, "type": "supergroup", "username": fmt.Sprintf("refresh_fixture_%d", offset)}
}

func chatRefreshFixtureReady(t *testing.T, a *App) {
	t.Helper()
	if _, err := a.DB.Exec("UPDATE ts_bot_chat_refresh_jobs SET not_before=0"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.DB.Exec("UPDATE ts_bot_chat_refresh_gates SET next_action_at=0"); err != nil {
		t.Fatal(err)
	}
}

func chatRefreshFixtureClaim(t *testing.T, a *App) Row {
	t.Helper()
	job, err := a.claimChatMetadataRefresh(context.Background(), chatRefreshFixtureBotID)
	if err != nil || job == nil {
		t.Fatalf("could not claim queue job: %v, %v", job, err)
	}
	return job
}

func TestChatMetadataRefreshQueueCoalescingMySQL(t *testing.T) {
	a := newCatalogKeywordSearchFixture(t)
	ctx := context.Background()
	first, err := a.enqueueChatMetadataRefresh(ctx, chatRefreshFixtureBotID, chatRefreshFixtureChat(1), 11, 101)
	if err != nil || boolean(first["coalesced"]) || str(first["state"]) != "pending" {
		t.Fatalf("first request not queued: %v, %v", first, err)
	}
	again, err := a.enqueueChatMetadataRefresh(ctx, chatRefreshFixtureBotID, chatRefreshFixtureChat(1), 12, 102)
	if err != nil || !boolean(again["coalesced"]) || integer(again["id"]) != integer(first["id"]) {
		t.Fatalf("duplicate request did not merge: %v, %v", again, err)
	}
	job, err := one(a.DB, "SELECT * FROM ts_bot_chat_refresh_jobs WHERE id=?", first["id"])
	if err != nil || str(job["hint_url"]) != "https://t.me/refresh_fixture_1" || integer(job["not_before"]) < time.Now().UnixMilli() ||
		integer(job["requested_by"]) != 11 || integer(job["request_message_id"]) != 101 {
		t.Fatalf("queue updated duplicate payload or lost initial scheduling delay: %v, %v", job, err)
	}
	chatRefreshFixtureReady(t, a)
	claimed := chatRefreshFixtureClaim(t, a)
	running, err := a.enqueueChatMetadataRefresh(ctx, chatRefreshFixtureBotID, chatRefreshFixtureChat(1), 13, 103)
	if err != nil || !boolean(running["coalesced"]) || str(running["state"]) != "running" {
		t.Fatal("running job did not merge duplicate request", running, err)
	}
	if err := a.finishChatMetadataRefresh(ctx, claimed, Row{"resource_id": 123}, nil); err != nil {
		t.Fatal(err)
	}
	cooldown, err := a.enqueueChatMetadataRefresh(ctx, chatRefreshFixtureBotID, chatRefreshFixtureChat(1), 14, 104)
	if err != nil || !boolean(cooldown["cooldown"]) || str(cooldown["state"]) != "done" {
		t.Fatal("completed job ignored cooldown", cooldown, err)
	}
	if _, err := a.DB.Exec("UPDATE ts_bot_chat_refresh_jobs SET requested_at=1,completed_at=1 WHERE id=?", first["id"]); err != nil {
		t.Fatal(err)
	}
	replay, err := a.enqueueChatMetadataRefresh(ctx, chatRefreshFixtureBotID, chatRefreshFixtureChat(1), 11, 101)
	if err != nil || !boolean(replay["cooldown"]) || str(replay["state"]) != "done" {
		t.Fatal("replayed update created another queue generation", replay, err)
	}
	requeued, err := a.enqueueChatMetadataRefresh(ctx, chatRefreshFixtureBotID, chatRefreshFixtureChat(1), 15, 105)
	if err != nil || boolean(requeued["cooldown"]) || str(requeued["state"]) != "pending" || integer(requeued["id"]) != integer(first["id"]) {
		t.Fatal("new request after cooldown did not reuse the queue row", requeued, err)
	}
}

func TestChatMetadataRefreshQueueConcurrentClaimsMySQL(t *testing.T) {
	a := newCatalogKeywordSearchFixture(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	results, failures := make(chan Row, 12), make(chan error, 12)
	for i := range 12 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			row, err := a.enqueueChatMetadataRefresh(ctx, chatRefreshFixtureBotID, chatRefreshFixtureChat(2), int64(i+1), int64(i+200))
			if err != nil {
				failures <- err
				return
			}
			results <- row
		}(i)
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		t.Fatal("concurrent enqueue failed", err)
	}
	close(results)
	var id int64
	coalesced := 0
	for row := range results {
		if id != 0 && id != integer(row["id"]) {
			t.Fatal("concurrent requests created duplicate jobs", id, row)
		}
		id = integer(row["id"])
		if boolean(row["coalesced"]) {
			coalesced++
		}
	}
	if coalesced != 11 {
		t.Fatalf("expected eleven merged requests, got %d", coalesced)
	}
	// Other chats are pending too, but the persisted bot gate allows only one
	// process to claim work in each 500ms window.
	for i := range 3 {
		if _, err := a.enqueueChatMetadataRefresh(ctx, chatRefreshFixtureBotID, chatRefreshFixtureChat(int64(i+3)), 1, int64(i+300)); err != nil {
			t.Fatal(err)
		}
	}
	chatRefreshFixtureReady(t, a)
	claims := make(chan Row, 12)
	claimErrors := make(chan error, 12)
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			row, err := a.claimChatMetadataRefresh(ctx, chatRefreshFixtureBotID)
			if err != nil {
				claimErrors <- err
			} else if row != nil {
				claims <- row
			}
		}()
	}
	wg.Wait()
	close(claimErrors)
	for err := range claimErrors {
		t.Fatal("concurrent claim failed", err)
	}
	close(claims)
	if len(claims) != 1 {
		t.Fatalf("bot-level gate admitted %d simultaneous jobs", len(claims))
	}
}

func TestChatMetadataRefreshLeaseFencingAndRecoveryMySQL(t *testing.T) {
	a := newCatalogKeywordSearchFixture(t)
	ctx := context.Background()
	if _, err := a.enqueueChatMetadataRefresh(ctx, chatRefreshFixtureBotID, chatRefreshFixtureChat(10), 1, 1001); err != nil {
		t.Fatal(err)
	}
	chatRefreshFixtureReady(t, a)
	first := chatRefreshFixtureClaim(t, a)
	if integer(first["attempts"]) != 1 || str(first["lease_token"]) == "" || integer(first["lease_until"]) <= time.Now().UnixMilli() {
		t.Fatal("claimed job has no bounded lease", first)
	}
	if _, err := a.DB.Exec("UPDATE ts_bot_chat_refresh_jobs SET lease_until=1 WHERE id=?", first["id"]); err != nil {
		t.Fatal(err)
	}
	chatRefreshFixtureReady(t, a)
	reclaimed := chatRefreshFixtureClaim(t, a)
	if str(reclaimed["lease_token"]) == str(first["lease_token"]) || integer(reclaimed["attempts"]) != 2 {
		t.Fatal("expired worker lease was not replaced", reclaimed)
	}
	if err := a.finishChatMetadataRefresh(ctx, first, Row{"resource_id": 999}, nil); !errors.Is(err, errChatMetadataRefreshLeaseLost) {
		t.Fatal("old worker overwrote a newer lease", err)
	}
	if err := a.finishChatMetadataRefresh(ctx, first, nil, &TelegramError{Code: 429, RetryAfter: 300}); !errors.Is(err, errChatMetadataRefreshLeaseLost) {
		t.Fatal("old worker flood result was not fenced", err)
	}
	gate, err := one(a.DB, "SELECT next_action_at FROM ts_bot_chat_refresh_gates WHERE bot_id=?", chatRefreshFixtureBotID)
	if err != nil || integer(gate["next_action_at"]) > time.Now().UnixMilli()+1000 {
		t.Fatal("old worker's flood wait stalled the current queue", gate, err)
	}
	if err := a.finishChatMetadataRefresh(ctx, reclaimed, Row{"resource_id": 123}, nil); err != nil {
		t.Fatal(err)
	}
	row, err := one(a.DB, "SELECT * FROM ts_bot_chat_refresh_jobs WHERE id=?", reclaimed["id"])
	if err != nil || str(row["state"]) != "done" || integer(row["resource_id"]) != 123 || integer(row["lease_until"]) != 0 {
		t.Fatal("current worker outcome not stored", row, err)
	}
}

func TestChatMetadataRefreshTenThousandQueuedChatsMySQL(t *testing.T) {
	a := newCatalogKeywordSearchFixture(t)
	// Four sets of ten digits create ten thousand distinct chats in one
	// statement. This exercises indexed claim behavior with a real backlog;
	// it is not a Telegram throughput or end-to-end load-test assertion.
	digits := `(SELECT 0 n UNION ALL SELECT 1 UNION ALL SELECT 2 UNION ALL SELECT 3
		UNION ALL SELECT 4 UNION ALL SELECT 5 UNION ALL SELECT 6 UNION ALL SELECT 7
		UNION ALL SELECT 8 UNION ALL SELECT 9)`
	statement := `INSERT INTO ts_bot_chat_refresh_jobs
		(bot_id,chat_id,chat_type,request_message_id,requested_at,not_before,created_at,updated_at)
		SELECT ?,-1009914000000-(a.n+10*b.n+100*c.n+1000*d.n),'supergroup',1,?,0,?,?
		FROM ` + digits + ` a CROSS JOIN ` + digits + ` b CROSS JOIN ` + digits + ` c CROSS JOIN ` + digits + ` d`
	if _, err := a.DB.Exec(statement, chatRefreshFixtureBotID, time.Now().UnixMilli(), now(), now()); err != nil {
		t.Fatal(err)
	}
	job := chatRefreshFixtureClaim(t, a)
	if integer(job["attempts"]) != 1 {
		t.Fatal("backlog job not claimed", job)
	}
	if err := a.finishChatMetadataRefresh(context.Background(), job, Row{"resource_id": 123}, nil); err != nil {
		t.Fatal(err)
	}
	var pending, done int64
	if err := a.DB.QueryRow("SELECT SUM(state='pending'),SUM(state='done') FROM ts_bot_chat_refresh_jobs WHERE bot_id=?", chatRefreshFixtureBotID).Scan(&pending, &done); err != nil {
		t.Fatal(err)
	}
	if pending != 9999 || done != 1 {
		t.Fatalf("claim changed unrelated backlog entries: pending=%d done=%d", pending, done)
	}
}

func TestChatMetadataRefreshMigrationPreservesQueueMySQL(t *testing.T) {
	a := newCatalogKeywordSearchFixture(t)
	ctx := context.Background()
	if _, err := a.enqueueChatMetadataRefresh(ctx, chatRefreshFixtureBotID, chatRefreshFixtureChat(50), 1, 5001); err != nil {
		t.Fatal(err)
	}
	chatRefreshFixtureReady(t, a)
	job := chatRefreshFixtureClaim(t, a)
	if _, err := a.DB.Exec(`INSERT INTO ts_telegram_chat_resources(chat_id,resource_id,bound_url_hash,updated_at)
		VALUES(?,?,?,?)`, job["chat_id"], 123, hash("https://t.me/refresh_fixture_50"), now()); err != nil {
		t.Fatal(err)
	}
	before, err := one(a.DB, "SELECT * FROM ts_bot_chat_refresh_jobs WHERE id=?", job["id"])
	if err != nil {
		t.Fatal(err)
	}
	gateBefore, err := one(a.DB, "SELECT * FROM ts_bot_chat_refresh_gates WHERE bot_id=?", chatRefreshFixtureBotID)
	if err != nil {
		t.Fatal(err)
	}
	bindingBefore, err := one(a.DB, "SELECT * FROM ts_telegram_chat_resources WHERE chat_id=?", job["chat_id"])
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := a.migrate(ctx, false); err != nil {
			t.Fatal(err)
		}
	}
	after, err := one(a.DB, "SELECT * FROM ts_bot_chat_refresh_jobs WHERE id=?", job["id"])
	if err != nil || encode(before) != encode(after) {
		t.Fatal("migration reset an in-flight queue job", before, after, err)
	}
	gateAfter, err := one(a.DB, "SELECT * FROM ts_bot_chat_refresh_gates WHERE bot_id=?", chatRefreshFixtureBotID)
	if err != nil || encode(gateBefore) != encode(gateAfter) {
		t.Fatal("migration reset the shared bot gate", gateBefore, gateAfter, err)
	}
	bindingAfter, err := one(a.DB, "SELECT * FROM ts_telegram_chat_resources WHERE chat_id=?", job["chat_id"])
	if err != nil || encode(bindingBefore) != encode(bindingAfter) {
		t.Fatal("migration reset the Telegram identity binding", bindingBefore, bindingAfter, err)
	}
}

func TestChatMetadataRefreshRetryAndBotFloodGateMySQL(t *testing.T) {
	a := newCatalogKeywordSearchFixture(t)
	ctx := context.Background()
	for i := range 2 {
		if _, err := a.enqueueChatMetadataRefresh(ctx, chatRefreshFixtureBotID, chatRefreshFixtureChat(int64(i+20)), 1, int64(i+2001)); err != nil {
			t.Fatal(err)
		}
	}
	chatRefreshFixtureReady(t, a)
	job := chatRefreshFixtureClaim(t, a)
	flood := &TelegramError{Code: 429, RetryAfter: 31, Description: "fixture flood wait"}
	before := time.Now().UnixMilli()
	if err := a.finishChatMetadataRefresh(ctx, job, nil, flood); err != nil {
		t.Fatal(err)
	}
	row, err := one(a.DB, "SELECT * FROM ts_bot_chat_refresh_jobs WHERE id=?", job["id"])
	gate, gateErr := one(a.DB, "SELECT next_action_at FROM ts_bot_chat_refresh_gates WHERE bot_id=?", chatRefreshFixtureBotID)
	if err != nil || gateErr != nil || str(row["state"]) != "pending" || integer(row["not_before"]) < before+31000 ||
		integer(gate["next_action_at"]) < before+31000 || integer(row["lease_until"]) != 0 {
		t.Fatalf("flood wait not persisted: job=%v gate=%v errors=%v/%v", row, gate, err, gateErr)
	}
	if next, err := a.claimChatMetadataRefresh(ctx, chatRefreshFixtureBotID); err != nil || next != nil {
		t.Fatal("another chat bypassed the bot flood gate", next, err)
	}
	chatRefreshFixtureReady(t, a)
	if _, err := a.DB.Exec("UPDATE ts_bot_chat_refresh_jobs SET attempts=4 WHERE id=?", job["id"]); err != nil {
		t.Fatal(err)
	}
	last := chatRefreshFixtureClaim(t, a)
	if integer(last["id"]) != integer(job["id"]) || integer(last["attempts"]) != 5 {
		t.Fatal("final attempt fixture not claimed", last)
	}
	if err := a.finishChatMetadataRefresh(ctx, last, nil, errors.New("temporary fixture failure")); err != nil {
		t.Fatal(err)
	}
	row, err = one(a.DB, "SELECT * FROM ts_bot_chat_refresh_jobs WHERE id=?", last["id"])
	if err != nil || str(row["state"]) != "failed" || integer(row["completed_at"]) == 0 {
		t.Fatal("exhausted job was not made terminal", row, err)
	}
}

func TestChatMetadataRefreshOutcomeClassification(t *testing.T) {
	at := int64(123456789)
	for _, tc := range []struct {
		name     string
		err      error
		attempts int64
		state    string
	}{
		{"successful", nil, 1, "done"},
		{"temporary network failure", errors.New("fixture network unavailable"), 1, "pending"},
		{"business refusal", catalogErr(403, "fixture unauthorized"), 1, "failed"},
		{"telegram refusal", &TelegramError{Code: 400, Description: "fixture invalid chat"}, 1, "failed"},
		{"temporary telegram failure", &TelegramError{Code: 503, Description: "fixture unavailable"}, 1, "pending"},
		{"last network retry", errors.New("fixture unavailable"), 5, "failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := chatMetadataRefreshOutcome(Row{"attempts": tc.attempts}, Row{"resource_id": 123}, tc.err, at)
			if str(out["state"]) != tc.state {
				t.Fatalf("unexpected outcome: %v", out)
			}
			if tc.state == "pending" && integer(out["not_before"]) <= at {
				t.Fatal("retry has no future deadline", out)
			}
		})
	}
}
