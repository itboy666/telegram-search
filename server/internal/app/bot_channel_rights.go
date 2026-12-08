package app

import (
	"context"
	"strings"
	"time"
)

const channelRightsCacheSeconds = 60
const channelRightsReadyNotice = "✅ 频道发送、编辑消息权限已授权。"
const channelRightsMissingNotice = "频道功能暂未开启。请将机器人设为频道管理员，并开启发送消息、编辑消息权限。"

func channelAdminMissingRights(member Row) []string {
	if str(member["status"]) != "administrator" {
		return []string{"管理员身份"}
	}
	var missing []string
	for _, right := range []struct{ field, label string }{
		{"can_post_messages", "发送消息"},
		{"can_edit_messages", "编辑消息"},
	} {
		if !boolean(member[right.field]) {
			missing = append(missing, right.label)
		}
	}
	return missing
}

func channelRightsMessage(missing string) string {
	text := channelRightsMissingNotice
	if missing != "" {
		text += "\n缺少权限：" + missing
	}
	return text + "\n补齐权限后，已启用的频道将自动恢复收录。"
}

func (a *App) saveChannelPermissions(ctx context.Context, botID int64, chat, member Row) ([]string, error) {
	missing := channelAdminMissingRights(member)
	_, err := a.DB.ExecContext(ctx, `UPDATE ts_bot_channels
		SET status=?,ingestion_ready=?,rights_checked_at=?,missing_rights=?,updated_at=?
		WHERE bot_id=? AND chat_id=?`,
		str(member["status"]), len(missing) == 0, time.Now().Unix(), strings.Join(missing, "、"), now(), botID, chat["id"])
	return missing, err
}

// Permission readiness never enables a source. Only an explicit operator
// configuration can allow public channel content into the catalog.
func (a *App) channelIngestionPermissions(ctx context.Context, botID int64, chat Row) (bool, error) {
	channel, err := one(a.DB, `SELECT enabled,status,ingestion_ready,rights_checked_at
		FROM ts_bot_channels WHERE bot_id=? AND chat_id=?`, botID, chat["id"])
	if err != nil || channel == nil || !boolean(channel["enabled"]) {
		return false, err
	}
	age := time.Now().Unix() - integer(channel["rights_checked_at"])
	if integer(channel["rights_checked_at"]) > 0 && age >= 0 && age < channelRightsCacheSeconds {
		return boolean(channel["ingestion_ready"]) && str(channel["status"]) == "administrator", nil
	}
	check, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	member, err := a.telegramForBot(check, botID, "getChatMember", Row{"chat_id": chat["id"], "user_id": botID})
	if err != nil || len(member) == 0 {
		_, dbErr := a.DB.ExecContext(ctx, `UPDATE ts_bot_channels
			SET ingestion_ready=0,rights_checked_at=?,missing_rights=?,updated_at=? WHERE bot_id=? AND chat_id=?`,
			time.Now().Unix(), "暂时无法确认机器人权限，请检查机器人仍在频道内并重试", now(), botID, chat["id"])
		return false, dbErr
	}
	missing, err := a.saveChannelPermissions(ctx, botID, chat, member)
	return len(missing) == 0, err
}

func (a *App) ChannelMembership(ctx context.Context, event Row, botID int64) error {
	chat, member := object(event["chat"]), object(event["new_chat_member"])
	if str(chat["type"]) != "channel" || botID <= 0 || integer(object(member["user"])["id"]) != botID {
		return nil
	}
	missing, err := a.saveChannelPermissions(ctx, botID, chat, member)
	if err != nil {
		return err
	}
	old := object(event["old_chat_member"])
	joined := (str(old["status"]) == "left" || str(old["status"]) == "kicked") && groupPresent(member)
	// A bot lacking posting permission cannot notify inside that channel.
	// Repeated equivalent updates do not generate another setup message.
	if str(member["status"]) != "administrator" || !boolean(member["can_post_messages"]) ||
		!joined && strings.Join(channelAdminMissingRights(old), "、") == strings.Join(missing, "、") {
		return nil
	}
	channel, err := one(a.DB, "SELECT enabled FROM ts_bot_channels WHERE bot_id=? AND chat_id=?", botID, chat["id"])
	if err != nil {
		return err
	}
	text := channelRightsReadyNotice
	if len(missing) > 0 {
		text = channelRightsMessage(strings.Join(missing, "、"))
	} else if channel != nil && boolean(channel["enabled"]) {
		text += "\n频道自动收录已开启，新帖子将自动收录。"
	} else {
		text += "\n如需自动收录，请由系统管理员启用此频道。"
	}
	if a.RateLimit("channel-rights-notice:"+str(botID)+":"+str(chat["id"]), 1, 30) != nil {
		return nil
	}
	_, err = a.telegramForBot(ctx, botID, "sendMessage", Row{"chat_id": chat["id"], "text": text, "disable_notification": true})
	return err
}
