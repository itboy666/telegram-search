package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Keep the ordinary-content and service-message switches separate: removing a
// join notice must not enable moderation of otherwise unrestricted messages.
func groupContentModerationEnabled(group Row) bool {
	return str(group["ad_mode"]) != "" && str(group["ad_mode"]) != "off" ||
		integer(group["flood_limit"]) > 0 || integer(group["message_max_chars"]) > 0 ||
		integer(group["message_max_lines"]) > 0 || boolean(group["block_media"]) ||
		boolean(group["block_forwards"]) || boolean(group["block_link_buttons"]) ||
		boolean(group["block_repeats"]) || boolean(group["spam_enabled"])
}

func groupMessageLines(text string) int {
	if text == "" {
		return 0
	}
	// CRLF is one line break. Also recognize pasted bare CR and Unicode line
	// separators, so a different newline encoding cannot bypass the limit.
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.NewReplacer("\r", "\n", "\u0085", "\n", "\u2028", "\n", "\u2029", "\n").Replace(text)
	return strings.Count(text, "\n") + 1
}

func groupMessageHasLinkButtons(message Row) bool {
	for _, line := range rowsOfRows(object(message["reply_markup"])["inline_keyboard"]) {
		for _, button := range line {
			if strings.TrimSpace(str(button["url"])) != "" ||
				strings.TrimSpace(str(object(button["login_url"])["url"])) != "" ||
				strings.TrimSpace(str(object(button["web_app"])["url"])) != "" {
				return true
			}
		}
	}
	return false
}

func groupRepeatedText(text string) string {
	// Case, zero-width characters, and whitespace variations should not turn
	// the same repeated advertisement into independent rate-limit buckets.
	return strings.Join(strings.Fields(securityClean(text)), " ")
}

func (a *App) groupFloodReason(botID, chatID, userID int64, message, group Row) (string, error) {
	if userID <= 0 || integer(message["edit_date"]) > 0 {
		return "", nil
	}
	checks := []struct {
		bucket         string
		limit, seconds int
	}{}
	if limit := int(integer(group["flood_limit"])); limit > 0 {
		checks = append(checks, struct {
			bucket         string
			limit, seconds int
		}{fmt.Sprintf("group-flood:%d:%d:%d", botID, chatID, userID), limit, 10})
	}
	text := str(message["text"])
	if text == "" {
		text = str(message["caption"])
	}
	if text = groupRepeatedText(text); text != "" && (boolean(group["block_repeats"]) || integer(group["flood_limit"]) > 0) {
		checks = append(checks, struct {
			bucket         string
			limit, seconds int
		}{fmt.Sprintf("group-repeat:%d:%d:%d:%s", botID, chatID, userID, hash(text)), 3, 30})
	}
	for _, check := range checks {
		if err := a.RateLimit(check.bucket, check.limit, check.seconds); err != nil {
			var limit *DomainError
			if errors.As(err, &limit) && limit.Status == 429 {
				return "刷屏或重复消息", nil
			}
			// A database outage is not evidence that a member sent spam.
			return "", err
		}
	}
	return "", nil
}

func (a *App) cleanupGroupServiceMessage(ctx context.Context, message Row, botID int64) error {
	chat := object(message["chat"])
	if (str(chat["type"]) != "group" && str(chat["type"]) != "supergroup") ||
		integer(chat["id"]) >= 0 || integer(message["message_id"]) <= 0 ||
		(len(rowsOf(message["new_chat_members"])) == 0 && len(object(message["left_chat_member"])) == 0) {
		return nil
	}
	group, err := one(a.DB, "SELECT id,cleanup_service_messages FROM ts_bot_groups WHERE bot_id=? AND chat_id=?", botID, chat["id"])
	if err != nil || group == nil || !boolean(group["cleanup_service_messages"]) {
		return err
	}
	if _, err = a.telegramForBot(ctx, botID, "deleteMessage", Row{"chat_id": chat["id"], "message_id": message["message_id"]}); err != nil {
		// Join verification and the welcome have already run. Never retry the
		// entire service event merely because Telegram could not remove a notice.
		_, err = a.DB.Exec("UPDATE ts_bot_groups SET last_error=? WHERE id=?", "进退群系统提示删除失败，请检查机器人删除消息权限；新人欢迎和验证已独立处理。", group["id"])
	}
	return err
}
