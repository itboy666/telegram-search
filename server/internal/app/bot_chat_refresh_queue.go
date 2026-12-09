package app

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"
)

const (
	chatMetadataRefreshLease       = 90 * time.Second
	chatMetadataRefreshCooldown    = 60 * time.Second
	chatMetadataRefreshClaimPeriod = 500 * time.Millisecond
	chatMetadataRefreshMaxAttempts = int64(5)
)

var errChatMetadataRefreshLeaseLost = errors.New("群频道资料更新租约已变更")

func chatMetadataRefreshSchemaMissing(err error) bool {
	var me *mysql.MySQLError
	return errors.As(err, &me) && me.Number == 1146 &&
		(strings.Contains(me.Message, "ts_bot_chat_refresh_jobs") || strings.Contains(me.Message, "ts_bot_chat_refresh_gates"))
}

// Enqueue performs no Telegram metadata requests. One row per bot/chat merges
// duplicate commands, bounds backlog, and prevents one chat from monopolizing
// the worker pool by repeatedly submitting the same update.
func (a *App) enqueueChatMetadataRefresh(ctx context.Context, botID int64, chat Row, requestedBy, messageID int64) (Row, error) {
	return a.enqueueChatMetadataRefreshRequest(ctx, botID, chat, requestedBy, messageID, false)
}

func (a *App) enqueueChatMetadataRefreshRequest(ctx context.Context, botID int64, chat Row, requestedBy, messageID int64, fromPanel bool) (Row, error) {
	kind, chatID := str(chat["type"]), integer(chat["id"])
	if botID <= 0 || chatID >= 0 || messageID <= 0 ||
		(kind != "group" && kind != "supergroup" && kind != "channel") {
		return nil, catalogErr(422, "请在需要更新资料的群组或频道内发送 /update。")
	}
	hint := ""
	if username := strings.ToLower(strings.TrimSpace(str(chat["username"]))); userNamePattern.MatchString(username) {
		hint = "https://t.me/" + username
	}
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	at := time.Now().UnixMilli()
	insert, err := tx.ExecContext(ctx, `INSERT INTO ts_bot_chat_refresh_jobs
		(bot_id,chat_id,chat_type,hint_url,requested_by,request_message_id,requested_at,not_before,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?) ON DUPLICATE KEY UPDATE id=id`,
		botID, chatID, kind, hint, requestedBy, messageID, at, at+1500, now(), now())
	if err != nil {
		return nil, err
	}
	inserted, err := insert.RowsAffected()
	if err != nil {
		return nil, err
	}
	job, err := one(tx, "SELECT * FROM ts_bot_chat_refresh_jobs WHERE bot_id=? AND chat_id=? FOR UPDATE", botID, chatID)
	if err != nil || job == nil {
		return nil, err
	}
	active := str(job["state"]) == "pending" || str(job["state"]) == "running"
	// A replay of the same Telegram command never creates another generation,
	// including when it is delivered after an earlier generation completed.
	oldCommand := !fromPanel && messageID <= integer(job["request_message_id"])
	cooldown := !active && (oldCommand ||
		at-max(integer(job["completed_at"]), integer(job["requested_at"])) < chatMetadataRefreshCooldown.Milliseconds())
	if !active && !cooldown {
		// An older panel may be reused without lowering the command replay fence.
		messageID = max(messageID, integer(job["request_message_id"]))
		_, err = tx.ExecContext(ctx, `UPDATE ts_bot_chat_refresh_jobs SET
			chat_type=?,hint_url=?,requested_by=?,request_message_id=?,state='pending',attempts=0,
			not_before=?,lease_until=0,lease_token='',requested_at=?,completed_at=0,resource_id=NULL,last_error='',updated_at=?
			WHERE id=?`, kind, hint, requestedBy, messageID, at+1500, at, now(), job["id"])
		if err != nil {
			return nil, err
		}
		job = catalogMerge(job, Row{"state": "pending", "requested_at": at, "completed_at": int64(0), "attempts": 0,
			"hint_url": hint, "request_message_id": messageID, "requested_by": requestedBy, "chat_type": kind})
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	coalesced := active && inserted == 0
	return Row{"id": job["id"], "state": job["state"], "coalesced": coalesced, "cooldown": cooldown}, nil
}

// Every claimant first locks the shared bot gate, then uses SKIP LOCKED on its
// candidate job. Both gates and leases work across processes, not only threads.
func (a *App) claimChatMetadataRefresh(ctx context.Context, botID int64) (Row, error) {
	if botID <= 0 {
		return nil, nil
	}
	if _, err := a.DB.ExecContext(ctx, "INSERT IGNORE INTO ts_bot_chat_refresh_gates(bot_id,next_action_at) VALUES(?,0)", botID); err != nil {
		return nil, err
	}
	tx, err := a.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	gate, err := one(tx, "SELECT next_action_at FROM ts_bot_chat_refresh_gates WHERE bot_id=? FOR UPDATE SKIP LOCKED", botID)
	if err != nil || gate == nil {
		return nil, err
	}
	at := time.Now().UnixMilli()
	if integer(gate["next_action_at"]) > at {
		return nil, nil
	}
	for range 8 {
		job, err := one(tx, `SELECT * FROM ts_bot_chat_refresh_jobs
			WHERE bot_id=? AND state='running' AND lease_until<=?
			ORDER BY lease_until,id LIMIT 1 FOR UPDATE SKIP LOCKED`, botID, at)
		if err != nil {
			return nil, err
		}
		if job == nil {
			job, err = one(tx, `SELECT * FROM ts_bot_chat_refresh_jobs
				WHERE bot_id=? AND state='pending' AND not_before<=?
				ORDER BY not_before,id LIMIT 1 FOR UPDATE SKIP LOCKED`, botID, at)
		}
		if err != nil || job == nil {
			// Commit any exhausted-lease rows retired earlier in this batch.
			if err == nil {
				err = tx.Commit()
			}
			return nil, err
		}
		if integer(job["attempts"]) >= chatMetadataRefreshMaxAttempts {
			if _, err = tx.ExecContext(ctx, `UPDATE ts_bot_chat_refresh_jobs
				SET state='failed',completed_at=?,lease_until=0,lease_token='',last_error=?,updated_at=? WHERE id=?`,
				at, "资料更新多次未完成，请稍后重新发送 /update。", now(), job["id"]); err != nil {
				return nil, err
			}
			continue
		}
		token := randomHex(16)
		until := at + chatMetadataRefreshLease.Milliseconds()
		if _, err = tx.ExecContext(ctx, `UPDATE ts_bot_chat_refresh_jobs
			SET state='running',attempts=attempts+1,lease_until=?,lease_token=?,updated_at=? WHERE id=?`,
			until, token, now(), job["id"]); err != nil {
			return nil, err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE ts_bot_chat_refresh_gates SET next_action_at=? WHERE bot_id=?",
			at+chatMetadataRefreshClaimPeriod.Milliseconds(), botID); err != nil {
			return nil, err
		}
		if err = tx.Commit(); err != nil {
			return nil, err
		}
		return catalogMerge(job, Row{"state": "running", "attempts": integer(job["attempts"]) + 1,
			"lease_until": until, "lease_token": token}), nil
	}
	return nil, tx.Commit()
}

func chatMetadataRefreshOutcome(job, result Row, taskErr error, at int64) Row {
	out := Row{"state": "done", "not_before": int64(0), "completed_at": at, "last_error": ""}
	if id := integer(result["resource_id"]); id > 0 {
		out["resource_id"] = id
	}
	if taskErr == nil {
		return out
	}
	out["state"], out["last_error"] = "failed", clip(taskErr.Error(), 500)
	retry := integer(job["attempts"]) < chatMetadataRefreshMaxAttempts
	delay := min(int64(300_000), int64(2000)<<min(int64(7), max(int64(0), integer(job["attempts"])-1)))
	var domain *DomainError
	var telegram *TelegramError
	if errors.As(taskErr, &domain) && domain.Status >= 400 && domain.Status < 500 {
		retry = false
	}
	if errors.As(taskErr, &telegram) {
		if telegram.Code == 429 {
			delay = max(int64(1000), int64(telegram.RetryAfter)*1000)
			out["_bot_gate"] = at + delay
		} else if telegram.Code >= 400 && telegram.Code < 500 {
			retry = false
		}
	}
	if retry {
		out["state"], out["completed_at"], out["not_before"] = "pending", int64(0), at+delay
	}
	return out
}

func (a *App) finishChatMetadataRefresh(ctx context.Context, job, result Row, taskErr error) error {
	at := time.Now().UnixMilli()
	out := chatMetadataRefreshOutcome(job, result, taskErr, at)
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Keep lock order identical to the claimant, including when propagating
	// Telegram's retry_after to every queued job for this bot.
	if integer(out["_bot_gate"]) > 0 {
		if _, err = tx.ExecContext(ctx, `INSERT INTO ts_bot_chat_refresh_gates(bot_id,next_action_at) VALUES(?,?)
			ON DUPLICATE KEY UPDATE next_action_at=GREATEST(next_action_at,VALUES(next_action_at))`,
			job["bot_id"], out["_bot_gate"]); err != nil {
			return err
		}
	}
	res, err := tx.ExecContext(ctx, `UPDATE ts_bot_chat_refresh_jobs
		SET state=?,not_before=?,completed_at=?,resource_id=?,last_error=?,lease_until=0,lease_token='',updated_at=?
		WHERE id=? AND bot_id=? AND state='running' AND lease_token=? AND lease_until>?`,
		out["state"], out["not_before"], out["completed_at"], out["resource_id"], out["last_error"], now(),
		job["id"], job["bot_id"], job["lease_token"], at)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected != 1 {
		return errChatMetadataRefreshLeaseLost
	}
	return tx.Commit()
}

// Once claims at most one item, so a caller can schedule a bounded pool without
// holding a database transaction during any Telegram request.
func (a *App) ChatMetadataRefreshOnce(ctx context.Context, botID int64) error {
	claim, cancel := context.WithTimeout(ctx, 3*time.Second)
	job, err := a.claimChatMetadataRefresh(claim, botID)
	cancel()
	if err != nil || job == nil {
		return err
	}
	work, stop := context.WithTimeout(ctx, 25*time.Second)
	result, taskErr := a.refreshTelegramChatMetadata(work, job)
	stop()
	store, done := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer done()
	return a.finishChatMetadataRefresh(store, job, result, taskErr)
}

// Four long-lived workers are independent of Telegram's long-polling request.
// Work remains durable across restarts and across multiple worker processes.
func (a *App) RunChatMetadataRefresh(ctx context.Context) {
	var workers sync.WaitGroup
	status := make(chan Row, 4)
	for range 4 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for ctx.Err() == nil {
				credentials, err := a.botCredentials()
				if err == nil && botCredentialID(credentials) > 0 {
					err = a.ChatMetadataRefreshOnce(ctx, botCredentialID(credentials))
				}
				state := Row{"state": "running", "last_error": nil}
				if err != nil && !errors.Is(err, errChatMetadataRefreshLeaseLost) {
					state["state"], state["last_error"] = "error", clip(err.Error(), 500)
					if chatMetadataRefreshSchemaMissing(err) {
						state["state"], state["last_error"] = "waiting", "请先执行数据库升级，启用群频道资料更新队列。"
					}
				} else if botCredentialID(credentials) <= 0 {
					state["state"], state["last_error"] = "waiting", "请先配置机器人。"
				}
				select {
				case status <- state:
				default:
				}
				if !waitContext(ctx, 250*time.Millisecond) {
					return
				}
			}
		}()
	}
	defer workers.Wait()
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	state := Row{"state": "starting", "workers": 4, "last_error": nil}
	for {
		select {
		case <-ctx.Done():
			a.setWorkerState("chat_metadata_refresh", Row{"state": "stopped", "heartbeat": time.Now().Unix()})
			return
		case next := <-status:
			state = catalogMerge(state, next)
		case <-ticker.C:
			a.setWorkerState("chat_metadata_refresh", catalogMerge(state, Row{"heartbeat": time.Now().Unix()}))
		}
	}
}
