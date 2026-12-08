package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/go-sql-driver/mysql"
)

const (
	channelNoticeSeconds = int64(5)
	channelNoticeLease   = 15 * time.Second
)

var errChannelNoticeLeaseLost = errors.New("频道提示处理租约已变更")

func channelNoticeText(seconds int64) string {
	return fmt.Sprintf("该帖子已收录，消息将在%d秒后自动删除！", seconds)
}

func channelNoticeNextTick(deadline, at int64) int64 {
	if at >= deadline {
		return at
	}
	remainingSeconds := (deadline - at + 999) / 1000
	return deadline - (remainingSeconds-1)*1000
}

func channelNoticeSchemaMissing(err error) bool {
	var me *mysql.MySQLError
	return errors.As(err, &me) && me.Number == 1146 &&
		(strings.Contains(me.Message, "ts_bot_channels") || strings.Contains(me.Message, "ts_bot_channel_posts"))
}

// Notice IDs only come from a successful sendMessage response. In particular,
// the source post ID must never become an edit/delete target, even on corrupt
// or partially migrated tracking rows.
func channelNoticeAction(row Row, at int64) (string, Row, error) {
	botID, chatID := integer(row["bot_id"]), integer(row["chat_id"])
	sourceID, noticeID := integer(row["message_id"]), integer(row["notice_message_id"])
	if botID <= 0 || chatID >= 0 || sourceID <= 0 {
		return "", nil, errors.New("频道提示的来源信息无效")
	}
	params := Row{"chat_id": chatID}
	switch str(row["notice_state"]) {
	case "pending", "sending":
		if noticeID != 0 {
			return "", nil, errors.New("已登记提示不能再次发送")
		}
		params["text"] = channelNoticeText(channelNoticeSeconds)
		params["disable_notification"] = true
		params["link_preview_options"] = Row{"is_disabled": true}
		params["reply_parameters"] = Row{"message_id": sourceID, "allow_sending_without_reply": true}
		return "sendMessage", params, nil
	case "countdown":
		if noticeID <= 0 || noticeID == sourceID {
			return "", nil, errors.New("提示消息 ID 无效，已阻止修改或删除原帖")
		}
		params["message_id"] = noticeID
		deadline := integer(row["notice_delete_at"])
		if deadline <= 0 {
			return "", nil, errors.New("频道提示缺少删除截止时间")
		}
		if at >= deadline {
			return "deleteMessage", params, nil
		}
		seconds := min(channelNoticeSeconds, max(int64(1), (deadline-at+999)/1000))
		params["text"] = channelNoticeText(seconds)
		params["link_preview_options"] = Row{"is_disabled": true}
		return "editMessageText", params, nil
	default:
		return "", nil, errors.New("频道提示状态不允许调用 Telegram")
	}
}

// All state transitions retain the original deadline. A delayed or failed edit
// may skip an intermediate number, but never extends the notice's five seconds.
func channelNoticeResult(row Row, method string, result Row, err error, at int64) Row {
	changes := Row{"lease_until": int64(0), "updated_at": now()}
	set := func(state, issue string, next int64) Row {
		changes["notice_state"], changes["last_error"], changes["next_attempt_at"] = state, issue, next
		return changes
	}
	if err == nil {
		switch method {
		case "sendMessage":
			id := integer(result["message_id"])
			if id <= 0 || id == integer(row["message_id"]) {
				return set("uncertain", "发送未返回有效提示 ID，已停止后续操作以保护原帖。", 0)
			}
			changes["notice_message_id"] = id
			changes["notice_delete_at"] = at + channelNoticeSeconds*1000
			return set("countdown", "", at+1000)
		case "editMessageText":
			return set("countdown", "", channelNoticeNextTick(integer(row["notice_delete_at"]), at))
		case "deleteMessage":
			if boolean(result["ok"]) {
				return set("done", "", 0)
			}
			err = errors.New("Telegram 未确认提示删除")
		}
	}
	if err == nil {
		return set("failed", "未知频道提示操作。", 0)
	}
	changes["attempts"] = integer(row["attempts"]) + 1
	var te *TelegramError
	if errors.As(err, &te) {
		desc := strings.ToLower(te.Description)
		if te.Code == 429 {
			// A 429 confirms that the operation was refused, so sending may be
			// retried. Other send errors can be ambiguous and must not resend.
			next := at + max(int64(1), int64(te.RetryAfter))*1000
			state := "countdown"
			if method == "sendMessage" {
				state = "pending"
			}
			return set(state, "Telegram 限流，已按等待时间安排重试。", next)
		}
		if method == "editMessageText" && te.Code == 400 && strings.Contains(desc, "message is not modified") {
			return set("countdown", "", channelNoticeNextTick(integer(row["notice_delete_at"]), at))
		}
		if te.Code == 400 && (strings.Contains(desc, "message to delete not found") ||
			strings.Contains(desc, "message to edit not found") || strings.Contains(desc, "message_id_invalid")) {
			return set("done", "", 0)
		}
		if te.Code == 400 && method == "editMessageText" {
			// An edit restriction does not imply a deletion restriction.
			return set("countdown", "提示无法修改，仍将在截止时间尝试删除。", max(at+1000, integer(row["notice_delete_at"])))
		}
		if te.Code == 400 || te.Code == 401 || te.Code == 403 || te.Code == 404 {
			return set("failed", "Telegram 拒绝频道提示操作，请检查机器人频道权限。", 0)
		}
	}
	if method == "sendMessage" {
		return set("uncertain", "提示发送结果未确认，为避免重复提示不自动重发。", 0)
	}
	// Edits and deletes are safe to retry, unlike an ambiguously delivered send.
	// A short retry reaches deletion promptly; repeated failures back off.
	delay := min(int64(30_000), 1000*(integer(row["attempts"])+1))
	return set("countdown", "提示操作暂未完成，已保留消息 ID 等待重试。", at+delay)
}

// RunChannelNotices is one bounded scheduler, independent of long polling.
// No per-post sleeping goroutines are retained, and deadlines survive restarts.
func (a *App) RunChannelNotices(ctx context.Context) {
	lastLog := time.Time{}
	nextState := time.Time{}
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for ctx.Err() == nil {
		credentials, err := a.botCredentials()
		if err == nil && str(credentials["token"]) != "" {
			err = a.ChannelNoticesOnce(ctx, botCredentialID(credentials))
		}
		if err != nil && ctx.Err() == nil && time.Since(lastLog) >= 30*time.Second {
			log.Print("channel notices: 提示任务暂未完成，保留已登记消息等待恢复")
			lastLog = time.Now()
		}
		if !time.Now().Before(nextState) && ctx.Err() == nil {
			state := Row{"state": "running", "heartbeat": time.Now().Unix(), "last_error": nil}
			if err != nil {
				state["state"], state["last_error"] = "retrying", "频道提示任务暂未完成。"
			}
			a.setWorkerState("channel_notices", state)
			nextState = time.Now().Add(20 * time.Second)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// ChannelNoticesOnce claims only short database leases. Telegram calls happen
// after commit, with a bounded concurrency of four and at most eight jobs.
func (a *App) ChannelNoticesOnce(ctx context.Context, botID int64) error {
	if botID <= 0 || a.DB == nil {
		return nil
	}
	at := time.Now().UnixMilli()
	rows, err := a.DB.QueryContext(ctx, `SELECT p.id FROM ts_bot_channel_posts p
		JOIN ts_bot_channels c ON c.bot_id=p.bot_id AND c.chat_id=p.chat_id
		WHERE p.bot_id=? AND p.notice_state IN ('pending','countdown','sending')
			AND p.next_attempt_at<=? AND p.lease_until<=? AND c.next_action_at<=?
		ORDER BY CASE WHEN p.notice_state='countdown' AND p.notice_delete_at<=? THEN 0
			WHEN p.notice_state='countdown' THEN 1 WHEN p.notice_state='sending' THEN 2 ELSE 3 END,
			p.next_attempt_at,p.id LIMIT 32`, botID, at, at, at, at)
	if channelNoticeSchemaMissing(err) {
		return nil
	}
	if err != nil {
		return err
	}
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			break
		}
		ids = append(ids, id)
	}
	_ = rows.Close()
	if err == nil {
		err = rows.Err()
	}
	if err != nil {
		return err
	}
	tasks := make([]Row, 0, 8)
	var claimError error
	for _, id := range ids {
		row, err := a.claimChannelNotice(ctx, botID, id)
		if err != nil {
			// Earlier claims are already durable. Deliver them before returning
			// this error instead of abandoning unissued sends as ambiguous.
			claimError = err
			break
		}
		if row != nil {
			tasks = append(tasks, row)
		}
		if len(tasks) == 8 {
			break
		}
	}
	var wg sync.WaitGroup
	workers := make(chan struct{}, 4)
	failures := make(chan error, len(tasks))
	for _, row := range tasks {
		workers <- struct{}{}
		wg.Add(1)
		go func(row Row) {
			defer wg.Done()
			defer func() { <-workers }()
			if err := a.deliverChannelNotice(ctx, row); err != nil {
				failures <- err
			}
		}(row)
	}
	wg.Wait()
	close(failures)
	allErrors := []error{claimError}
	for err := range failures {
		allErrors = append(allErrors, err)
	}
	return errors.Join(allErrors...)
}

func (a *App) claimChannelNotice(ctx context.Context, botID, id int64) (Row, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	tx, err := a.DB.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Read the identity before locking, then always acquire channel -> notice.
	var chatID int64
	err = tx.QueryRowContext(ctx, "SELECT chat_id FROM ts_bot_channel_posts WHERE id=? AND bot_id=?", id, botID).Scan(&chatID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	channel, err := one(tx, "SELECT enabled,ingestion_ready,next_action_at FROM ts_bot_channels WHERE bot_id=? AND chat_id=? FOR UPDATE", botID, chatID)
	if err != nil || channel == nil {
		return nil, err
	}
	at := time.Now().UnixMilli()
	if integer(channel["next_action_at"]) > at {
		return nil, nil
	}
	row, err := one(tx, "SELECT * FROM ts_bot_channel_posts WHERE id=? AND bot_id=? FOR UPDATE", id, botID)
	if err != nil || row == nil {
		return nil, err
	}
	if integer(row["lease_until"]) > at || integer(row["next_attempt_at"]) > at {
		return nil, nil
	}
	state := str(row["notice_state"])
	if state != "pending" && state != "countdown" && state != "sending" {
		return nil, nil
	}
	terminate := func(state, issue string) (Row, error) {
		if _, err := tx.ExecContext(ctx, `UPDATE ts_bot_channel_posts
			SET notice_state=?,last_error=?,lease_until=0,next_attempt_at=0,updated_at=? WHERE id=?`,
			state, issue, now(), id); err != nil {
			return nil, err
		}
		return nil, tx.Commit()
	}
	if state == "sending" {
		return terminate("uncertain", "发送进程中断，送达结果未知，不自动重发或猜测消息 ID。")
	}
	if state == "pending" {
		created, err := time.ParseInLocation("2006-01-02 15:04:05", str(row["created_at"]), location)
		if err != nil || time.Since(created) > 2*time.Minute {
			return terminate("skipped", "提示任务已过时，跳过补发。")
		}
		if !boolean(channel["enabled"]) {
			return terminate("skipped", "频道自动收录已停用，取消未发送提示。")
		}
		if !boolean(channel["ingestion_ready"]) {
			return terminate("skipped", "频道管理权限不足，取消未发送提示。")
		}
		var status string
		err = tx.QueryRowContext(ctx, "SELECT status FROM ts_resources WHERE id=?", row["resource_id"]).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) || err == nil && status != "published" {
			return terminate("skipped", "资源已删除或不可公开，取消未发送提示。")
		}
		if err != nil {
			return nil, err
		}
	} else if deadline := integer(row["notice_delete_at"]); deadline > 0 && at-deadline >= (47*time.Hour).Milliseconds() {
		return terminate("failed", "提示超过 Telegram 删除时限，停止重试。")
	}
	if _, _, err = channelNoticeAction(row, at); err != nil {
		return terminate("failed", err.Error())
	}
	lease := at + channelNoticeLease.Milliseconds()
	nextState := state
	if state == "pending" {
		nextState = "sending"
	}
	if _, err = tx.ExecContext(ctx, "UPDATE ts_bot_channel_posts SET notice_state=?,lease_until=?,updated_at=? WHERE id=?", nextState, lease, now(), id); err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, "UPDATE ts_bot_channels SET next_action_at=?,updated_at=? WHERE bot_id=? AND chat_id=?", at+1000, now(), botID, chatID); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	row["notice_state"], row["lease_until"] = nextState, lease
	row["_channel_next_action_at"] = at + 1000
	return row, nil
}

func (a *App) deliverChannelNotice(ctx context.Context, row Row) error {
	// A flood wait can arrive after this batch was claimed. Check the persisted
	// channel gate and lease again before starting a not-yet-issued request.
	var channelGate, currentLease int64
	var channelEnabled, channelReady bool
	var currentState string
	if err := a.DB.QueryRowContext(ctx, `SELECT c.next_action_at,p.lease_until,p.notice_state,c.enabled,c.ingestion_ready
		FROM ts_bot_channel_posts p JOIN ts_bot_channels c ON c.bot_id=p.bot_id AND c.chat_id=p.chat_id
		WHERE p.id=? AND p.bot_id=? AND p.chat_id=? AND p.message_id=?`,
		row["id"], row["bot_id"], row["chat_id"], row["message_id"]).Scan(&channelGate, &currentLease, &currentState, &channelEnabled, &channelReady); err != nil {
		return errors.Join(err, a.releaseUnsentChannelNotice(ctx, row, time.Now().UnixMilli()+1000))
	}
	at := time.Now().UnixMilli()
	if currentLease != integer(row["lease_until"]) || currentState != str(row["notice_state"]) {
		return errChannelNoticeLeaseLost
	}
	if currentState == "sending" && (!channelEnabled || !channelReady) {
		return a.saveChannelNoticeResult(ctx, row, Row{"notice_state": "skipped", "last_error": "频道已停用或管理权限不足，取消未发送提示。", "lease_until": 0, "next_attempt_at": 0, "updated_at": now()})
	}
	if currentLease-at < 4000 {
		// Leave room for the three-second network timeout. This worker knows it
		// has not sent anything yet, so it can safely return its own short lease.
		return errors.Join(errChannelNoticeLeaseLost, a.releaseUnsentChannelNotice(ctx, row, at+1000))
	}
	if channelGate > integer(row["_channel_next_action_at"]) && channelGate > at {
		return a.releaseUnsentChannelNotice(ctx, row, channelGate)
	}
	method, params, err := channelNoticeAction(row, at)
	if err != nil {
		return a.saveChannelNoticeResult(ctx, row, Row{"notice_state": "failed", "last_error": err.Error(), "lease_until": 0, "next_attempt_at": 0, "updated_at": now()})
	}
	if err = ctx.Err(); err != nil {
		return errors.Join(err, a.releaseUnsentChannelNotice(ctx, row, at+1000))
	}
	request, cancel := context.WithTimeout(ctx, 3*time.Second)
	result, deliveryError := a.telegramForBot(request, integer(row["bot_id"]), method, params)
	cancel()
	// If shutdown interrupts the network request, persist its known/unknown
	// outcome using a short independent context before the worker exits.
	store, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer stop()
	changes := channelNoticeResult(row, method, result, deliveryError, time.Now().UnixMilli())
	if err = a.saveChannelNoticeResult(store, row, changes); err != nil {
		if errors.Is(err, errChannelNoticeLeaseLost) && method == "sendMessage" &&
			deliveryError == nil && str(changes["notice_state"]) == "countdown" {
			// A process pause can outlive a checked lease. Preserve the actual
			// returned ID if another sweep only marked that send as uncertain;
			// never replace a different recorded notice or guess its identity.
			return a.recoverSentChannelNotice(store, row, changes)
		}
		return err
	}
	var te *TelegramError
	if errors.As(deliveryError, &te) && te.Code == 429 {
		// Telegram can apply a bot-wide flood wait. Persist it for every
		// configured channel, so restarts and other schedulers respect it.
		_, err = a.DB.ExecContext(store, `UPDATE ts_bot_channels
			SET next_action_at=GREATEST(next_action_at,?),last_error=?,updated_at=? WHERE bot_id=?`,
			changes["next_attempt_at"], changes["last_error"], now(), row["bot_id"])
	}
	return err
}

// A preflight failure is not an ambiguous send: no HTTP request was made.
// Release such claims even during shutdown, so they remain safely retryable.
func (a *App) releaseUnsentChannelNotice(ctx context.Context, row Row, next int64) error {
	store, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	state := str(row["notice_state"])
	if state == "sending" {
		state = "pending"
	}
	return a.saveChannelNoticeResult(store, row, Row{"notice_state": state, "lease_until": 0, "next_attempt_at": next, "updated_at": now()})
}

func (a *App) saveChannelNoticeResult(ctx context.Context, row, changes Row) error {
	keys, args := []string{}, []any{}
	for _, key := range []string{"notice_state", "notice_message_id", "notice_delete_at", "next_attempt_at", "lease_until", "attempts", "last_error", "updated_at"} {
		if value, ok := changes[key]; ok {
			keys, args = append(keys, key+"=?"), append(args, value)
		}
	}
	args = append(args, row["id"], row["bot_id"], row["lease_until"])
	result, err := a.DB.ExecContext(ctx, "UPDATE ts_bot_channel_posts SET "+strings.Join(keys, ",")+" WHERE id=? AND bot_id=? AND lease_until=?", args...)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errChannelNoticeLeaseLost
	}
	return nil
}

func (a *App) recoverSentChannelNotice(ctx context.Context, row, changes Row) error {
	result, err := a.DB.ExecContext(ctx, `UPDATE ts_bot_channel_posts
		SET notice_state='countdown',notice_message_id=?,notice_delete_at=?,next_attempt_at=?,
			lease_until=0,last_error='',updated_at=?
		WHERE id=? AND bot_id=? AND chat_id=? AND message_id=? AND notice_message_id IS NULL
			AND notice_state IN ('sending','uncertain')`,
		changes["notice_message_id"], changes["notice_delete_at"], changes["next_attempt_at"], now(),
		row["id"], row["bot_id"], row["chat_id"], row["message_id"])
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errChannelNoticeLeaseLost
	}
	return nil
}
