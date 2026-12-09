package app

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"
)

const (
	botTransientLease       = 15 * time.Second
	botTransientMaxAttempts = int64(20)
	botTransientBatch       = 8
)

var errBotTransientLeaseLost = errors.New("临时提示清理租约已变更")

// Call only with a message ID returned by a successful bot send. The original
// command/post is retained for a second guard at the actual deletion boundary.
// A replay must neither duplicate cleanup nor extend the first deadline.
func (a *App) queueBotTransientCleanup(ctx context.Context, botID, chatID, messageID, sourceMessageID int64, delay time.Duration) error {
	if botID <= 0 || chatID >= 0 || messageID <= 0 || sourceMessageID <= 0 || messageID == sourceMessageID || delay < 0 || delay >= 47*time.Hour {
		return catalogErr(422, "临时提示消息信息无效，已阻止删除原消息。")
	}
	return insertBotTransientCleanup(ctx, a.DB, botID, chatID, messageID, sourceMessageID, delay)
}

// A chat_member event has no source message. A negative source equal to the
// negated bot receipt ID explicitly identifies a bot-originated welcome, not
// a reply. Only the successful welcome-send path may create this marker; the
// ordinary reply enqueue API above continues to reject every non-positive
// source. Saving this in the welcome transaction avoids a separate scheduler.
func queueBotWelcomeCleanup(ctx context.Context, tx *sql.Tx, botID, chatID, messageID int64) error {
	if botID <= 0 || chatID >= 0 || messageID <= 0 {
		return catalogErr(422, "欢迎消息信息无效，已阻止自动删除。")
	}
	return insertBotTransientCleanup(ctx, tx, botID, chatID, messageID, -messageID, 5*time.Second)
}

func insertBotTransientCleanup(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, botID, chatID, messageID, sourceMessageID int64, delay time.Duration) error {
	at := time.Now()
	due := at.Add(delay).UnixMilli()
	_, err := db.ExecContext(ctx, `INSERT IGNORE INTO ts_bot_transient_messages
		(bot_id,chat_id,message_id,source_message_id,due_at,next_attempt_at,expires_at,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?)`, botID, chatID, messageID, sourceMessageID, due, due, at.Add(47*time.Hour).UnixMilli(), now(), now())
	return err
}

func botTransientSchemaMissing(err error) bool {
	var me *mysql.MySQLError
	return errors.As(err, &me) && me.Number == 1146 &&
		(strings.Contains(me.Message, "ts_bot_transient_messages") || strings.Contains(me.Message, "ts_bot_transient_cleanup_gates"))
}

// RunBotTransientCleanup has no per-message timers. All deadlines and retry
// information are durable; another process can resume expired short leases.
func (a *App) RunBotTransientCleanup(ctx context.Context) {
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	lastLog, nextState := time.Time{}, time.Time{}
	for ctx.Err() == nil {
		credentials, err := a.botCredentials()
		if err == nil && str(credentials["token"]) != "" {
			err = a.BotTransientCleanupOnce(ctx, botCredentialID(credentials))
		}
		if err != nil && ctx.Err() == nil && time.Since(lastLog) >= 30*time.Second {
			log.Print("bot transient cleanup: 临时提示保留在队列，等待恢复")
			lastLog = time.Now()
		}
		if !time.Now().Before(nextState) && ctx.Err() == nil {
			state := Row{"state": "running", "heartbeat": time.Now().Unix(), "last_error": nil}
			if err != nil {
				state["state"], state["last_error"] = "retrying", "临时提示清理暂未完成。"
			}
			a.setWorkerState("bot_transient_cleanup", state)
			nextState = time.Now().Add(20 * time.Second)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (a *App) BotTransientCleanupOnce(ctx context.Context, botID int64) error {
	if botID <= 0 || a.DB == nil {
		return nil
	}
	tasks, err := a.claimBotTransientCleanup(ctx, botID)
	if botTransientSchemaMissing(err) {
		return nil
	}
	if err != nil || len(tasks) == 0 {
		return err
	}
	var wg sync.WaitGroup
	failures := make(chan error, len(tasks))
	for _, row := range tasks {
		wg.Add(1)
		go func(row Row) {
			defer wg.Done()
			if err := a.deliverBotTransientCleanup(ctx, row); err != nil {
				failures <- err
			}
		}(row)
	}
	wg.Wait()
	close(failures)
	var errs []error
	for err := range failures {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (a *App) claimBotTransientCleanup(ctx context.Context, botID int64) ([]Row, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	tx, err := a.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// A no-op duplicate UPDATE acquires the gate's exclusive lock directly.
	// INSERT IGNORE followed by a lock upgrade can deadlock parallel claimers.
	if _, err := tx.ExecContext(ctx, `INSERT INTO ts_bot_transient_cleanup_gates(bot_id) VALUES(?)
		ON DUPLICATE KEY UPDATE bot_id=?`, botID, botID); err != nil {
		return nil, err
	}
	gate, err := one(tx, "SELECT next_claim_at,blocked_until FROM ts_bot_transient_cleanup_gates WHERE bot_id=? FOR UPDATE", botID)
	if err != nil {
		return nil, err
	}
	at := time.Now().UnixMilli()
	if integer(gate["next_claim_at"]) > at || integer(gate["blocked_until"]) > at {
		return nil, nil
	}
	// Terminal rows remain available for inspection until their original
	// expiry; they never re-enter the due queue.
	if _, err := tx.ExecContext(ctx, `DELETE FROM ts_bot_transient_messages
		WHERE bot_id=? AND expires_at<=? AND lease_until<=? LIMIT 1000`, botID, at, at); err != nil {
		return nil, err
	}
	rows, err := query(tx, `SELECT * FROM ts_bot_transient_messages
		WHERE bot_id=? AND state='pending' AND next_attempt_at<=? AND due_at<=?
			AND expires_at>? AND lease_until<=?
		ORDER BY next_attempt_at,id LIMIT ? FOR UPDATE SKIP LOCKED`,
		botID, at, at, at, at, botTransientBatch)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		token, lease := randomHex(16), at+botTransientLease.Milliseconds()
		if _, err := tx.ExecContext(ctx, `UPDATE ts_bot_transient_messages
			SET lease_token=?,lease_until=?,updated_at=? WHERE id=?`, token, lease, now(), row["id"]); err != nil {
			return nil, err
		}
		row["lease_token"], row["lease_until"] = token, lease
	}
	if len(rows) > 0 {
		if _, err := tx.ExecContext(ctx, "UPDATE ts_bot_transient_cleanup_gates SET next_claim_at=? WHERE bot_id=?", at+500, botID); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return rows, nil
}

func botTransientDeleteParams(row Row) (Row, error) {
	botID, chatID := integer(row["bot_id"]), integer(row["chat_id"])
	messageID, sourceID := integer(row["message_id"]), integer(row["source_message_id"])
	// Reply receipts retain a real source ID. Bot-originated welcomes have no
	// source message and must carry the exact paired negative receipt marker.
	validSource := sourceID > 0 && messageID != sourceID || messageID > 0 && sourceID == -messageID
	if botID <= 0 || chatID >= 0 || messageID <= 0 || !validSource {
		return nil, errors.New("提示消息身份无效，已阻止删除原消息。")
	}
	return Row{"chat_id": chatID, "message_id": messageID}, nil
}

func (a *App) deliverBotTransientCleanup(ctx context.Context, row Row) error {
	current, err := one(a.DB, `SELECT p.*,g.blocked_until FROM ts_bot_transient_messages p
		JOIN ts_bot_transient_cleanup_gates g ON g.bot_id=p.bot_id
		WHERE p.id=? AND p.bot_id=?`, row["id"], row["bot_id"])
	if err != nil {
		return err
	}
	at := time.Now().UnixMilli()
	if current == nil || str(current["state"]) != "pending" || str(current["lease_token"]) != str(row["lease_token"]) ||
		integer(current["lease_until"]) != integer(row["lease_until"]) {
		return errBotTransientLeaseLost
	}
	// Re-read all identities, not just the lease, so corrupted or manually
	// altered tracking rows can never delete the original command/post.
	for _, field := range []string{"bot_id", "chat_id", "message_id", "source_message_id"} {
		if str(current[field]) != str(row[field]) {
			return a.saveBotTransientCleanup(ctx, row, "failed", "提示消息身份已变更，停止清理。", 0, false)
		}
	}
	if integer(current["expires_at"]) <= at {
		return a.saveBotTransientCleanup(ctx, row, "failed", "已超过提示消息清理时限。", 0, false)
	}
	if next := max(integer(current["blocked_until"]), integer(current["next_attempt_at"]), integer(current["due_at"])); next > at {
		return a.saveBotTransientCleanup(ctx, row, "pending", str(current["last_error"]), next, false)
	}
	if integer(current["lease_until"])-at < 4000 {
		return a.saveBotTransientCleanup(ctx, row, "pending", "清理租约即将到期，等待重新领取。", at+500, false)
	}
	params, err := botTransientDeleteParams(current)
	if err != nil {
		return a.saveBotTransientCleanup(ctx, row, "failed", err.Error(), 0, false)
	}
	if err := ctx.Err(); err != nil {
		return a.saveBotTransientCleanup(ctx, row, "pending", "清理已取消，等待恢复。", at+1000, false)
	}
	request, cancel := context.WithTimeout(ctx, 3*time.Second)
	result, deliveryError := a.telegramForBot(request, integer(row["bot_id"]), "deleteMessage", params)
	cancel()
	if deliveryError == nil && !boolean(result["ok"]) {
		deliveryError = errors.New("Telegram 未确认提示删除")
	}
	at = time.Now().UnixMilli()
	if deliveryError == nil {
		return a.saveBotTransientCleanup(ctx, row, "done", "", 0, false)
	}
	var te *TelegramError
	if errors.As(deliveryError, &te) {
		desc := strings.ToLower(te.Description)
		if te.Code == 400 && (strings.Contains(desc, "message to delete not found") || strings.Contains(desc, "message_id_invalid")) {
			return a.saveBotTransientCleanup(ctx, row, "done", "", 0, false)
		}
		if te.Code == 429 {
			next := at + max(int64(1), int64(te.RetryAfter))*1000
			return a.deferBotTransientFlood(ctx, row, next)
		}
		if te.Code == 400 || te.Code == 401 || te.Code == 403 || te.Code == 404 {
			return a.saveBotTransientCleanup(ctx, row, "failed", "Telegram 拒绝删除提示，请检查机器人权限。", 0, true)
		}
	}
	if integer(row["attempts"])+1 >= botTransientMaxAttempts {
		return a.saveBotTransientCleanup(ctx, row, "failed", "临时提示清理多次失败，停止自动重试。", 0, true)
	}
	delay := min(int64(300_000), int64(2000)<<min(integer(row["attempts"]), int64(8)))
	return a.saveBotTransientCleanup(ctx, row, "pending", "临时提示删除暂未确认，已安排重试。", at+delay, true)
}

func (a *App) saveBotTransientCleanup(ctx context.Context, row Row, state, issue string, next int64, failedAttempt bool) error {
	store, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	increment := 0
	if failedAttempt {
		increment = 1
	}
	result, err := a.DB.ExecContext(store, `UPDATE ts_bot_transient_messages
		SET state=?,last_error=?,next_attempt_at=?,attempts=attempts+?,lease_token='',lease_until=0,updated_at=?
		WHERE id=? AND bot_id=? AND state='pending' AND lease_token=? AND lease_until=?`,
		state, clip(issue, 500), next, increment, now(), row["id"], row["bot_id"], row["lease_token"], row["lease_until"])
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return errBotTransientLeaseLost
	}
	return err
}

func (a *App) deferBotTransientFlood(ctx context.Context, row Row, next int64) error {
	store, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	tx, err := a.DB.BeginTx(store, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Lock the same bot gate before task rows as the claiming transaction.
	if _, err := tx.ExecContext(store, `UPDATE ts_bot_transient_cleanup_gates
		SET blocked_until=GREATEST(blocked_until,?) WHERE bot_id=?`, next, row["bot_id"]); err != nil {
		return err
	}
	state := "pending"
	if integer(row["attempts"])+1 >= botTransientMaxAttempts {
		state = "failed"
	}
	result, err := tx.ExecContext(store, `UPDATE ts_bot_transient_messages
		SET state=?,attempts=attempts+1,next_attempt_at=?,last_error=?,lease_token='',lease_until=0,updated_at=?
		WHERE id=? AND bot_id=? AND state='pending' AND lease_token=? AND lease_until=?`,
		state, next, "Telegram 限流，已按等待时间安排清理。", now(), row["id"], row["bot_id"], row["lease_token"], row["lease_until"])
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errBotTransientLeaseLost
	}
	if _, err := tx.ExecContext(store, `UPDATE ts_bot_transient_messages
		SET next_attempt_at=GREATEST(next_attempt_at,?) WHERE bot_id=? AND state='pending'`, next, row["bot_id"]); err != nil {
		return err
	}
	return tx.Commit()
}
