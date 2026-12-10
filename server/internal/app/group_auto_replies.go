package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/go-sql-driver/mysql"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

const groupReplyRuleLimit = 100
const groupReplyContentLimit = 3500
const groupReplyReceiptTTL = 7 * 24 * time.Hour

func normalizeGroupReplyKeyword(text string) string {
	return cases.Fold().String(strings.Join(strings.Fields(norm.NFKC.String(text)), " "))
}

func validateGroupReply(input Row, creating bool) (Row, error) {
	values := Row{}
	for field, value := range input {
		switch field {
		case "keyword":
			keyword, ok := value.(string)
			keyword = strings.TrimSpace(keyword)
			normalized := normalizeGroupReplyKeyword(keyword)
			if !ok || normalized == "" || strings.ContainsAny(keyword, "\r\n\x00") ||
				utf8.RuneCountInString(keyword) > 100 || utf8.RuneCountInString(normalized) > 200 {
				return nil, groupReplyFieldError(field, "请输入 1–100 字的单行关键词。")
			}
			values["keyword"], values["keyword_normalized"] = keyword, normalized
			values["keyword_hash"] = hash(normalized)
		case "match_mode":
			mode, ok := value.(string)
			if !ok || (mode != "exact" && mode != "fuzzy") {
				return nil, groupReplyFieldError(field, "请选择精准匹配或模糊匹配。")
			}
			values[field] = mode
		case "content":
			text, ok := value.(string)
			text = strings.TrimSpace(text)
			if !ok || text == "" || strings.ContainsRune(text, '\x00') || len(utf16.Encode([]rune(text))) > groupReplyContentLimit {
				return nil, groupReplyFieldError(field, fmt.Sprintf("请输入 1–%d 字的回复内容。", groupReplyContentLimit))
			}
			values[field] = text
		case "enabled":
			if str(value) != "0" && str(value) != "1" {
				return nil, groupReplyFieldError(field, "请选择启用或停用。")
			}
			values[field] = integer(value)
		default:
			return nil, groupReplyFieldError(field, "此字段无法修改。")
		}
	}
	if creating {
		if values["keyword"] == nil {
			return nil, groupReplyFieldError("keyword", "请输入关键词。")
		}
		if values["content"] == nil {
			return nil, groupReplyFieldError("content", "请输入回复内容。")
		}
		if values["match_mode"] == nil {
			values["match_mode"] = "fuzzy"
		}
		if values["enabled"] == nil {
			values["enabled"] = 1
		}
	}
	return values, nil
}

func groupReplyFieldError(field, message string) error {
	return &DomainError{Status: 422, Message: message, Fields: map[string]string{field: message}}
}

func groupReplyGroup(db Queryer, groupID int64, lock bool) (Row, error) {
	statement := "SELECT id,bot_id,chat_id,keyword_replies_enabled FROM ts_bot_groups WHERE id=?"
	if lock {
		statement += " FOR UPDATE"
	}
	group, err := one(db, statement, groupID)
	if err == nil && group == nil {
		err = catalogErr(404, "群记录不存在。")
	}
	return group, err
}

func (a *App) saveGroupReply(groupID, ruleID, adminID, telegramID int64, input Row) (Row, error) {
	values, err := validateGroupReply(input, ruleID == 0)
	if err != nil {
		return nil, err
	}
	return cTx(a, func(tx *sql.Tx) (Row, error) {
		group, err := groupReplyGroup(tx, groupID, true)
		if err != nil {
			return nil, err
		}
		id := ruleID
		action := "编辑群关键词回复"
		record := catalogMerge(values, Row{"updated_at": now(), "updated_by": telegramID})
		if id == 0 {
			total, countErr := cCount(tx, "SELECT COUNT(*) FROM ts_bot_group_reply_rules WHERE group_id=?", groupID)
			if countErr != nil {
				return nil, countErr
			}
			if total >= groupReplyRuleLimit {
				return nil, catalogErr(409, fmt.Sprintf("每个群最多配置 %d 条关键词回复。", groupReplyRuleLimit))
			}
			record = catalogMerge(record, Row{
				"group_id": groupID, "bot_id": group["bot_id"], "chat_id": group["chat_id"],
				"created_at": record["updated_at"], "created_by": telegramID,
			})
			id, err = catalogInsert(tx, "bot_group_reply_rules", record)
			action = "新增群关键词回复"
		} else {
			current, readErr := one(tx, "SELECT * FROM ts_bot_group_reply_rules WHERE id=? AND group_id=?", id, groupID)
			if readErr != nil {
				return nil, readErr
			}
			if current == nil {
				return nil, catalogErr(404, "本群没有这条关键词回复。")
			}
			if len(values) == 0 {
				return current, nil
			}
			err = catalogUpdate(tx, "bot_group_reply_rules", id, record)
		}
		var duplicate *mysql.MySQLError
		if errors.As(err, &duplicate) && duplicate.Number == 1062 {
			return nil, catalogErr(409, "本群已有同一关键词及匹配方式的规则。")
		}
		if err != nil {
			return nil, err
		}
		if err = catalogAudit(tx, adminID, action, groupReplyAuditDetail(groupID, id, telegramID)); err != nil {
			return nil, err
		}
		return one(tx, "SELECT * FROM ts_bot_group_reply_rules WHERE id=? AND group_id=?", id, groupID)
	})
}

func groupReplyAuditDetail(groupID, ruleID, telegramID int64) string {
	detail := fmt.Sprintf("群记录 #%d，回复规则 #%d", groupID, ruleID)
	if telegramID > 0 {
		detail += fmt.Sprintf("，Telegram 管理员 %d", telegramID)
	}
	return detail
}

func (a *App) deleteGroupReply(groupID, ruleID, adminID, telegramID int64) error {
	_, err := cTx(a, func(tx *sql.Tx) (Row, error) {
		if _, err := groupReplyGroup(tx, groupID, true); err != nil {
			return nil, err
		}
		r, err := tx.Exec("DELETE FROM ts_bot_group_reply_rules WHERE id=? AND group_id=?", ruleID, groupID)
		if err != nil {
			return nil, err
		}
		deleted, err := r.RowsAffected()
		if err != nil {
			return nil, err
		}
		if deleted != 1 {
			return nil, catalogErr(404, "本群没有这条关键词回复。")
		}
		return nil, catalogAudit(tx, adminID, "删除群关键词回复", groupReplyAuditDetail(groupID, ruleID, telegramID))
	})
	return err
}

func selectGroupReply(text string, rules []Row) Row {
	var best Row
	var bestLength int
	var bestExact bool
	for _, rule := range rules {
		key := str(rule["keyword_normalized"])
		exact := str(rule["match_mode"]) == "exact"
		if key == "" || exact && text != key || !exact && !strings.Contains(text, key) {
			continue
		}
		length := utf8.RuneCountInString(key)
		if best == nil || exact && !bestExact ||
			exact == bestExact && (length > bestLength || length == bestLength && integer(rule["id"]) < integer(best["id"])) {
			best, bestLength, bestExact = rule, length, exact
		}
	}
	return best
}

// GroupKeywordReply runs after moderation and ahead of the group's search gate.
// A matched message is consumed even when throttled, so it cannot also start a search.
func (a *App) GroupKeywordReply(ctx context.Context, m Row, botID int64) (bool, error) {
	chat, user := object(m["chat"]), object(m["from"])
	chatID, userID, messageID := integer(chat["id"]), integer(user["id"]), integer(m["message_id"])
	if botID <= 0 || chatID >= 0 || userID <= 0 || userID == botID || messageID <= 0 ||
		!slices.Contains([]string{"group", "supergroup"}, str(chat["type"])) || boolean(user["is_bot"]) ||
		m["edit_date"] != nil || m["sender_chat"] != nil || m["forward_origin"] != nil || m["forward_from"] != nil ||
		m["forward_from_chat"] != nil || m["forward_date"] != nil || m["via_bot"] != nil || boolean(m["is_automatic_forward"]) {
		return false, nil
	}
	text := strings.TrimSpace(str(m["text"]))
	if text == "" || strings.HasPrefix(text, "/") {
		return false, nil
	}
	// Query only matching candidates' metadata and keep previous deliveries
	// visible even when an administrator has already paused or removed a rule.
	rules, err := query(a.DB, `SELECT r.id,r.group_id,r.match_mode,r.keyword_normalized,r.keyword_hash,
		d.rule_id AS delivered_rule_id,d.state AS delivery_state,d.not_before
		FROM ts_bot_groups g
		LEFT JOIN ts_bot_group_reply_deliveries d ON d.bot_id=g.bot_id AND d.chat_id=g.chat_id AND d.message_id=?
		LEFT JOIN ts_bot_group_reply_rules r ON r.bot_id=g.bot_id AND r.chat_id=g.chat_id AND
			r.enabled=1 AND g.keyword_replies_enabled=1 AND
			(d.rule_id IS NULL OR d.state='retry' AND r.id=d.rule_id)
		WHERE g.bot_id=? AND g.chat_id=? AND (d.rule_id IS NOT NULL OR r.id IS NOT NULL)
		ORDER BY r.id LIMIT ?`, messageID, botID, chatID, groupReplyRuleLimit)
	if err != nil || len(rules) == 0 {
		return false, err
	}
	retrying := integer(rules[0]["delivered_rule_id"]) > 0
	if retrying && (str(rules[0]["delivery_state"]) != "retry" || integer(rules[0]["id"]) == 0) {
		return true, nil
	}
	if retrying && integer(rules[0]["not_before"]) > time.Now().Unix() {
		return true, &TelegramError{Code: 429, Description: "关键词回复等待 Telegram 限流冷却。", RetryAfter: int(integer(rules[0]["not_before"]) - time.Now().Unix())}
	}
	rule := selectGroupReply(normalizeGroupReplyKeyword(text), rules)
	if rule == nil {
		return retrying, nil
	}
	allowed, err := a.GroupSearchAllowed(botID, chatID, userID)
	if err != nil || !allowed {
		return true, err
	}
	if !retrying {
		for _, quota := range []struct {
			key            string
			limit, seconds int
		}{
			{fmt.Sprintf("group-reply-user:%d:%d:%d", botID, chatID, userID), 3, 60},
			{fmt.Sprintf("group-reply-chat:%d:%d", botID, chatID), 12, 60},
			{fmt.Sprintf("group-reply-bot:%d", botID), 12, 1},
		} {
			if err = a.RateLimit(quota.key, quota.limit, quota.seconds); err != nil {
				var limited *DomainError
				if errors.As(err, &limited) && limited.Status == 429 {
					return true, nil
				}
				return true, err
			}
		}
	}
	ruleID := integer(rule["id"])
	var gateDelay int64
	selected, err := cTx(a, func(tx *sql.Tx) (Row, error) {
		gateDelay, err = reserveGroupAutoReplyGate(tx, botID, integer(rule["group_id"]))
		if err != nil {
			return nil, err
		}
		current, err := one(tx, `SELECT r.content FROM ts_bot_group_reply_rules r
			JOIN ts_bot_groups g ON g.id=r.group_id AND g.keyword_replies_enabled=1
			WHERE r.id=? AND r.bot_id=? AND r.chat_id=? AND r.enabled=1 AND r.keyword_hash=? AND r.match_mode=?
			FOR SHARE`, ruleID, botID, chatID, rule["keyword_hash"], rule["match_mode"])
		if err != nil || current == nil {
			return nil, err
		}
		if gateDelay > 0 {
			next := (time.Now().UnixMilli() + gateDelay + 999) / 1000
			receipt, err := tx.Exec(`INSERT IGNORE INTO ts_bot_group_reply_deliveries
				(bot_id,chat_id,message_id,rule_id,state,not_before,created_at,updated_at,expires_at)
				VALUES(?,?,?,?,'retry',?,?,?,?)`, botID, chatID, messageID, ruleID, next, now(), now(), future(groupReplyReceiptTTL))
			if err != nil {
				return nil, err
			}
			affected, err := receipt.RowsAffected()
			if err != nil {
				return nil, err
			}
			if affected == 0 {
				existing, err := one(tx, `SELECT rule_id,state FROM ts_bot_group_reply_deliveries
					WHERE bot_id=? AND chat_id=? AND message_id=? FOR UPDATE`, botID, chatID, messageID)
				if err != nil || str(existing["state"]) != "retry" || integer(existing["rule_id"]) != ruleID {
					return nil, err
				}
				if _, err := tx.Exec(`UPDATE ts_bot_group_reply_deliveries SET not_before=GREATEST(not_before,?),updated_at=?
					WHERE bot_id=? AND chat_id=? AND message_id=?`, next, now(), botID, chatID, messageID); err != nil {
					return nil, err
				}
			}
			return current, nil
		}
		receipt, err := tx.Exec(`INSERT IGNORE INTO ts_bot_group_reply_deliveries
			(bot_id,chat_id,message_id,rule_id,state,created_at,updated_at,expires_at)
			VALUES(?,?,?,?,'sending',?,?,?)`, botID, chatID, messageID, ruleID, now(), now(), future(groupReplyReceiptTTL))
		if err != nil {
			return nil, err
		}
		affected, err := receipt.RowsAffected()
		if err != nil {
			return nil, err
		}
		if affected == 0 {
			receipt, err = tx.Exec(`UPDATE ts_bot_group_reply_deliveries SET state='sending',not_before=0,updated_at=?
				WHERE bot_id=? AND chat_id=? AND message_id=? AND rule_id=? AND state='retry' AND not_before<=?`,
				now(), botID, chatID, messageID, ruleID, time.Now().Unix())
			if err != nil {
				return nil, err
			}
			affected, err = receipt.RowsAffected()
			if err != nil || affected != 1 {
				return nil, err
			}
		}
		return current, nil
	})
	if err != nil || selected == nil {
		return true, err
	}
	if gateDelay > 0 {
		return true, &TelegramError{Code: 429, Description: "关键词回复等待群消息发送间隔。", RetryAfter: int((gateDelay + 999) / 1000)}
	}

	params := catalogMerge(replyContext(m), Row{
		"chat_id": chatID, "text": selected["content"], "link_preview_options": Row{"is_disabled": true},
	})
	result, sendErr := a.telegramForBot(ctx, botID, "sendMessage", params)
	var telegramErr *TelegramError
	if errors.As(sendErr, &telegramErr) && telegramErr.Code == 400 {
		description := strings.ToLower(telegramErr.Description)
		if strings.Contains(description, "message to be replied") || strings.Contains(description, "reply message not found") {
			delete(params, "reply_parameters")
			result, sendErr = a.telegramForBot(ctx, botID, "sendMessage", params)
		}
	}
	if sendErr == nil && integer(result["message_id"]) <= 0 {
		sendErr = errors.New("Telegram 回复结果缺少消息编号")
	}
	return true, a.finishGroupKeywordReply(botID, chatID, messageID, ruleID, result, sendErr)
}

func (a *App) finishGroupKeywordReply(botID, chatID, messageID, ruleID int64, result Row, sendErr error) error {
	var telegramErr *TelegramError
	if errors.As(sendErr, &telegramErr) && telegramErr.Code == 429 {
		// Telegram confirmed that it did not send the reply. The update queue can
		// retry after the cooldown, while an ambiguous transport failure is final.
		delay := time.Duration(max(1, telegramErr.RetryAfter)) * time.Second
		_, err := cTx(a, func(tx *sql.Tx) (Row, error) {
			if _, err := tx.Exec(`UPDATE ts_bot_group_announcement_gates SET next_at=GREATEST(next_at,?)
				WHERE bot_id=? AND group_id=0`, time.Now().Add(delay).UnixMilli(), botID); err != nil {
				return nil, err
			}
			_, err := tx.Exec(`UPDATE ts_bot_group_reply_deliveries
				SET state='retry',not_before=?,last_error=?,updated_at=?
				WHERE bot_id=? AND chat_id=? AND message_id=? AND state='sending'`,
				time.Now().Add(delay).Unix(), clip(sendErr.Error(), 255), now(), botID, chatID, messageID)
			return nil, err
		})
		if err != nil {
			return err
		}
		return sendErr
	}
	_, err := cTx(a, func(tx *sql.Tx) (Row, error) {
		state, issue := "sent", ""
		if sendErr != nil {
			state, issue = "uncertain", clip(sendErr.Error(), 255)
			if telegramErr != nil && telegramErr.Code >= 400 && telegramErr.Code < 500 {
				state = "failed"
			}
		}
		saved, err := tx.Exec(`UPDATE ts_bot_group_reply_deliveries
			SET state=?,reply_message_id=?,last_error=?,updated_at=?
			WHERE bot_id=? AND chat_id=? AND message_id=? AND state='sending'`,
			state, integer(result["message_id"]), issue, now(), botID, chatID, messageID)
		if err != nil {
			return nil, err
		}
		affected, err := saved.RowsAffected()
		if err != nil || affected != 1 || state != "sent" {
			return nil, err
		}
		_, err = tx.Exec("UPDATE ts_bot_group_reply_rules SET hit_count=hit_count+1,last_hit_at=? WHERE id=?", time.Now().Unix(), ruleID)
		return nil, err
	})
	return err
}

// Announcements and keyword replies share the same bot-wide and per-group
// pacing rows. Concurrent processes cannot exceed their combined send budget.
func reserveGroupAutoReplyGate(tx *sql.Tx, botID, groupID int64) (int64, error) {
	at := time.Now()
	for _, id := range []int64{0, groupID} {
		if _, err := tx.Exec("INSERT IGNORE INTO ts_bot_group_announcement_gates(bot_id,group_id,next_at) VALUES(?,?,0)", botID, id); err != nil {
			return 0, err
		}
		gate, err := one(tx, "SELECT next_at FROM ts_bot_group_announcement_gates WHERE bot_id=? AND group_id=? FOR UPDATE", botID, id)
		if err != nil {
			return 0, err
		}
		if delay := integer(gate["next_at"]) - at.UnixMilli(); delay > 0 {
			return delay, nil
		}
	}
	if _, err := tx.Exec("UPDATE ts_bot_group_announcement_gates SET next_at=? WHERE bot_id=? AND group_id=0", at.Add(200*time.Millisecond).UnixMilli(), botID); err != nil {
		return 0, err
	}
	_, err := tx.Exec("UPDATE ts_bot_group_announcement_gates SET next_at=? WHERE bot_id=? AND group_id=?", at.Add(4*time.Second).UnixMilli(), botID, groupID)
	return 0, err
}

func (a *App) GroupKeywordReplyMaintenanceOnce(ctx context.Context) error {
	_, err := a.DB.ExecContext(ctx, "DELETE FROM ts_bot_group_reply_deliveries WHERE expires_at<=? ORDER BY expires_at LIMIT 1000", now())
	return err
}
