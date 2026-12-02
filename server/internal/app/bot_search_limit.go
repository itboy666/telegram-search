package app

import (
	"context"
	"errors"
	"strings"

	"golang.org/x/text/width"
)

const botSearchLengthWarning = "消息长度过长，请限制在 10 个中文字符以内（英文、数字最多 20 个）。"

// Count full-width characters as two units and everything else as at least
// one, so invisible characters cannot be used to bypass the input limit.
func botSearchTooLong(keyword string) bool {
	units := 0
	for _, r := range strings.TrimSpace(keyword) {
		switch width.LookupRune(r).Kind() {
		case width.EastAsianWide, width.EastAsianFullwidth:
			units += 2
		default:
			units++
		}
		if units > 20 {
			return true
		}
	}
	return false
}

func (a *App) rejectLongBotSearch(ctx context.Context, m Row, botID int64, keyword string) (bool, error) {
	if !botSearchTooLong(keyword) {
		return false, nil
	}
	chat := object(m["chat"])
	chatID := integer(chat["id"])
	if chatID < 0 && botID > 0 && integer(m["message_id"]) > 0 {
		// Refresh only for rejected input; normal searches need no permission
		// request, and a stale membership cache cannot authorize a deletion.
		self, err := a.Telegram(ctx, "getChatMember", Row{"chat_id": chatID, "user_id": botID})
		canDelete := str(self["status"]) == "administrator" && (str(chat["type"]) == "group" || boolean(self["can_delete_messages"]))
		if err == nil && canDelete {
			result, err := a.Telegram(ctx, "deleteMessage", Row{"chat_id": chatID, "message_id": m["message_id"]})
			var te *TelegramError
			if err == nil && boolean(result["ok"]) || errors.As(err, &te) && te.Code == 400 && strings.Contains(strings.ToLower(te.Description), "message to delete not found") {
				return true, nil
			}
		}
	}
	// Also covers private chats, lost permissions and messages that cannot
	// be deleted. Keep the original topic and tolerate a missing reply target.
	return true, a.sendText(ctx, chatID, botSearchLengthWarning, replyContext(m))
}
