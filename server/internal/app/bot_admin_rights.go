package app

import (
	"context"
	"fmt"
	"strings"
)

// Telegram's group invitation link only accepts these chatAdminRights names.
// Posting/editing channel messages and managing channel direct messages are
// channel-only. Telegram's native welcome-message right is not an invitation
// link option and is unrelated to the ordinary sendMessage welcome we use.
func botGroupAuthorizationURL(username string) string {
	username = strings.TrimPrefix(strings.TrimSpace(username), "@")
	if username == "" || len(username) > 32 {
		return ""
	}
	for _, r := range username {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_') {
			return ""
		}
	}
	rights := []string{"delete_messages", "restrict_members", "pin_messages"}
	return "https://t.me/" + username + "?startgroup=manage&admin=" + strings.Join(rights, "+")
}

// These are the permissions Telegram suggests when an operator adds the bot
// as an administrator. They do not grant access: the operator may change them,
// so each chat must still pass its live membership checks.
func botDefaultAdministratorRights(forChannels bool) Row {
	rights := Row{
		"is_anonymous":              false,
		"can_manage_chat":           true,
		"can_delete_messages":       false,
		"can_manage_video_chats":    false,
		"can_restrict_members":      false,
		"can_promote_members":       false,
		"can_change_info":           false,
		"can_invite_users":          false,
		"can_post_stories":          false,
		"can_edit_stories":          false,
		"can_delete_stories":        false,
		"can_send_welcome_messages": false,
	}
	if forChannels {
		rights["can_post_messages"] = true
		rights["can_edit_messages"] = true
		rights["can_manage_direct_messages"] = false
	} else {
		// Telegram treats can_manage_chat as implied whenever another
		// administrator right is granted; the three scoped rights below are
		// the only additional group capabilities requested.
		rights["can_manage_chat"] = true
		rights["can_delete_messages"] = true
		rights["can_restrict_members"] = true
		rights["can_pin_messages"] = true
		rights["can_manage_topics"] = false
		rights["can_manage_tags"] = false
	}
	return rights
}

func (a *App) syncBotAdministratorRights(ctx context.Context) error {
	for _, forChannels := range []bool{false, true} {
		target := "群组"
		if forChannels {
			target = "频道"
		}
		result, err := a.Telegram(ctx, "setMyDefaultAdministratorRights", Row{
			"for_channels": forChannels,
			"rights":       botDefaultAdministratorRights(forChannels),
		})
		if err != nil {
			return fmt.Errorf("同步%s默认管理员授权请求失败：%w", target, err)
		}
		if !boolean(result["ok"]) {
			return fmt.Errorf("同步%s默认管理员授权请求未获确认", target)
		}
	}
	return nil
}
