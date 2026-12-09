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
	rights := []string{
		"change_info", "delete_messages", "restrict_members", "invite_users",
		"pin_messages", "manage_topics", "promote_members", "manage_video_chats",
		"manage_chat", "post_stories", "edit_stories", "delete_stories", "manage_tags",
	}
	return "https://t.me/" + username + "?startgroup=manage&admin=" + strings.Join(rights, "+")
}

// These are the permissions Telegram suggests when an operator adds the bot
// as an administrator. They do not grant access: the operator may change them,
// so each chat must still pass its live membership checks.
func botDefaultAdministratorRights(forChannels bool) Row {
	rights := Row{
		"is_anonymous":              false,
		"can_manage_chat":           true,
		"can_delete_messages":       !forChannels,
		"can_manage_video_chats":    !forChannels,
		"can_restrict_members":      !forChannels,
		"can_promote_members":       !forChannels,
		"can_change_info":           !forChannels,
		"can_invite_users":          !forChannels,
		"can_post_stories":          !forChannels,
		"can_edit_stories":          !forChannels,
		"can_delete_stories":        !forChannels,
		"can_send_welcome_messages": false,
	}
	if forChannels {
		rights["can_post_messages"] = true
		rights["can_edit_messages"] = true
		rights["can_manage_direct_messages"] = false
	} else {
		rights["can_pin_messages"] = true
		rights["can_manage_topics"] = true
		rights["can_manage_tags"] = true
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
