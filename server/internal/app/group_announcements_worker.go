package app

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

const groupAnnouncementLease = 30 * time.Second

// Claims use the indexed runnable timestamp. The lease and both pacing gates
// live in MySQL so several worker processes share one outbound schedule.
func (a *App) claimGroupAnnouncement(ctx context.Context, botID int64) (Row, error) {
	if _, err := a.DB.ExecContext(ctx, "INSERT IGNORE INTO ts_bot_group_announcement_gates(bot_id,group_id,next_at) VALUES(?,0,0)", botID); err != nil {
		return nil, err
	}
	tx, err := a.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	at := time.Now()
	gate, err := one(tx, "SELECT next_at FROM ts_bot_group_announcement_gates WHERE bot_id=? AND group_id=0 FOR UPDATE SKIP LOCKED", botID)
	if err != nil || gate == nil || integer(gate["next_at"]) > at.UnixMilli() {
		return nil, err
	}
	task, err := one(tx, `SELECT * FROM ts_bot_group_announcements
		WHERE bot_id=? AND enabled=1 AND ready_at<=? ORDER BY ready_at,id LIMIT 1 FOR UPDATE SKIP LOCKED`, botID, at.UnixMilli())
	if err != nil || task == nil {
		return nil, err
	}
	group, err := one(tx, "SELECT id,chat_id,status,announcements_enabled FROM ts_bot_groups WHERE id=? AND bot_id=?", task["group_id"], botID)
	if err != nil {
		return nil, err
	}
	// The previous worker may have sent before stopping. An expired lease
	// advances to the next occurrence instead of replaying that occurrence.
	if str(task["lease_token"]) != "" || group == nil || !boolean(group["announcements_enabled"]) ||
		(str(group["status"]) != "administrator" && str(group["status"]) != "member") {
		enabled := group != nil && boolean(group["announcements_enabled"])
		values := groupAnnouncementRunValues(task, enabled, at)
		values["last_error"] = "本轮发送结果未确认，已跳过并保留后续计划。"
		if str(task["lease_token"]) == "" {
			values["last_error"] = "本群定时消息已暂停或机器人已离开群组。"
		}
		if err = catalogUpdate(tx, groupAnnouncementTable, integer(task["id"]), values); err != nil {
			return nil, err
		}
		return nil, tx.Commit()
	}
	if _, err = tx.Exec("INSERT IGNORE INTO ts_bot_group_announcement_gates(bot_id,group_id,next_at) VALUES(?,?,0)", botID, group["id"]); err != nil {
		return nil, err
	}
	groupGate, err := one(tx, "SELECT next_at FROM ts_bot_group_announcement_gates WHERE bot_id=? AND group_id=? FOR UPDATE", botID, group["id"])
	if err != nil {
		return nil, err
	}
	if next := integer(groupGate["next_at"]); next > at.UnixMilli() {
		if _, err = tx.Exec("UPDATE ts_bot_group_announcements SET ready_at=? WHERE id=?", next, task["id"]); err != nil {
			return nil, err
		}
		return nil, tx.Commit()
	}
	token := randomHex(16)
	if _, err = tx.Exec("UPDATE ts_bot_group_announcements SET ready_at=?,lease_token=? WHERE id=?", at.Add(groupAnnouncementLease).UnixMilli(), token, task["id"]); err != nil {
		return nil, err
	}
	if _, err = tx.Exec("UPDATE ts_bot_group_announcement_gates SET next_at=? WHERE bot_id=? AND group_id=0", at.Add(200*time.Millisecond).UnixMilli(), botID); err != nil {
		return nil, err
	}
	if _, err = tx.Exec("UPDATE ts_bot_group_announcement_gates SET next_at=? WHERE bot_id=? AND group_id=?", at.Add(4*time.Second).UnixMilli(), botID, group["id"]); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return catalogMerge(task, Row{"lease_token": token, "chat_id": group["chat_id"]}), nil
}

func (a *App) finishGroupAnnouncement(ctx context.Context, task Row, sent bool, sendErr error) error {
	at := time.Now()
	values := groupAnnouncementRunValues(task, true, at)
	values["last_error"] = ""
	if sent {
		values["last_sent_at"] = cDate(at)
	} else if sendErr != nil {
		values["last_error"] = "本次消息未能确认发送，已跳过本轮，请检查群权限和聊天记录。"
	}
	var telegramErr *TelegramError
	if errors.As(sendErr, &telegramErr) {
		if telegramErr.Code == 429 {
			delay := time.Duration(max(1, telegramErr.RetryAfter)) * time.Second
			values["ready_at"], values["retry_count"] = at.Add(delay).UnixMilli(), min(int64(255), integer(task["retry_count"])+1)
			values["next_run_at"] = task["next_run_at"]
			values["last_error"] = "Telegram 限流，已按指定等待时间保留本轮任务。"
		} else if telegramErr.Code == 400 || telegramErr.Code == 403 {
			values["last_error"] = "Telegram 拒绝发送本轮消息，请检查群权限及消息内容。"
		}
	}
	tx, err := a.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Keep the same gate -> task ordering used by claims when recording 429.
	if errors.As(sendErr, &telegramErr) && telegramErr.Code == 429 {
		if _, err = tx.Exec("UPDATE ts_bot_group_announcement_gates SET next_at=GREATEST(next_at,?) WHERE bot_id=? AND group_id=0", values["ready_at"], task["bot_id"]); err != nil {
			return err
		}
	}
	current, err := one(tx, "SELECT lease_token FROM ts_bot_group_announcements WHERE id=? FOR UPDATE", task["id"])
	if err != nil {
		return err
	}
	if current == nil || str(current["lease_token"]) != str(task["lease_token"]) {
		return nil
	}
	if err = catalogUpdate(tx, groupAnnouncementTable, integer(task["id"]), values); err != nil {
		return err
	}
	return tx.Commit()
}

func (a *App) dispatchGroupAnnouncement(ctx context.Context, task Row, credential Row) error {
	// Re-read immediately before the network operation. Any disable, removal,
	// or schedule edit that invalidated the lease prevents this occurrence.
	current, err := one(a.DB, `SELECT a.content,a.enabled,a.lease_token,g.chat_id,g.status,g.announcements_enabled
		FROM ts_bot_group_announcements a JOIN ts_bot_groups g ON g.id=a.group_id
		WHERE a.id=? AND a.bot_id=?`, task["id"], task["bot_id"])
	if err != nil {
		return err
	}
	if current == nil || str(current["lease_token"]) != str(task["lease_token"]) || !boolean(current["enabled"]) ||
		!boolean(current["announcements_enabled"]) || (str(current["status"]) != "administrator" && str(current["status"]) != "member") {
		return a.finishGroupAnnouncement(ctx, task, false, catalogErr(409, "群配置已改变。"))
	}
	currentCredential, err := a.botCredentials()
	if err != nil || botCredentialID(currentCredential) != integer(task["bot_id"]) || str(currentCredential["version"]) != str(credential["version"]) {
		return a.finishGroupAnnouncement(ctx, task, false, catalogErr(409, "机器人凭据已变更。"))
	}
	sendCtx, cancel := context.WithTimeout(withBotUpdateCredential(ctx, credential), 12*time.Second)
	defer cancel()
	message, sendErr := a.telegramForBot(sendCtx, integer(task["bot_id"]), "sendMessage", Row{
		"chat_id": current["chat_id"], "text": current["content"], "link_preview_options": Row{"is_disabled": true},
	})
	sent := sendErr == nil && integer(message["message_id"]) > 0
	if sendErr == nil && !sent {
		sendErr = errors.New("Telegram 发送响应未包含消息编号")
	}
	return a.finishGroupAnnouncement(ctx, task, sent, sendErr)
}

// One bounded claim per pass is enough when the worker ticks at the bot gate
// period. Due rows remain persistent across restarts and missed occurrences
// produce one send followed by a future schedule, without a catch-up burst.
func (a *App) GroupAnnouncementsOnce(ctx context.Context) error {
	credential, err := a.botCredentials()
	if err != nil {
		return err
	}
	botID := botCredentialID(credential)
	if botID <= 0 || str(credential["token"]) == "" {
		return nil
	}
	task, err := a.claimGroupAnnouncement(ctx, botID)
	if err != nil || task == nil {
		return err
	}
	return a.dispatchGroupAnnouncement(ctx, task, credential)
}
