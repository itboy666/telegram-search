package app

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"
)

var channelUsernamePattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{3,31}$`)

func channelTargetUsername(target string) (string, error) {
	target = strings.TrimSpace(target)
	target = strings.TrimPrefix(target, "https://t.me/")
	target = strings.TrimPrefix(target, "@")
	target = strings.TrimSuffix(target, "/")
	if !channelUsernamePattern.MatchString(target) {
		return "", errors.New("请填写公开频道的 @用户名或 https://t.me/用户名。")
	}
	return strings.ToLower(target), nil
}

// ConfigureChannelIngestion is an explicit operator opt-in, not a side effect
// of somebody adding the bot to a channel. Bind access to the numeric chat ID.
func (a *App) ConfigureChannelIngestion(ctx context.Context, target string, enabled bool) (Row, error) {
	target, err := channelTargetUsername(target)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	bot, err := a.Telegram(ctx, "getMe", Row{})
	if err != nil {
		return nil, err
	}
	chat, err := a.Telegram(ctx, "getChat", Row{"chat_id": "@" + target})
	if err != nil {
		return nil, err
	}
	botID, chatID := integer(bot["id"]), integer(chat["id"])
	if botID <= 0 || chatID >= 0 || str(chat["type"]) != "channel" || !channelUsernamePattern.MatchString(str(chat["username"])) {
		return nil, errors.New("自动收录目前只接受公开频道，不会公开私人频道内容。")
	}
	var member Row
	if enabled {
		member, err = a.Telegram(ctx, "getChatMember", Row{"chat_id": chatID, "user_id": botID})
		if err != nil {
			return nil, err
		}
		if missing := channelAdminMissingRights(member); len(missing) > 0 {
			if _, err = a.saveChannelPermissions(ctx, botID, chat, member); err != nil {
				return nil, err
			}
			return nil, errors.New(channelRightsMessage(strings.Join(missing, "、")))
		}
	}
	_, err = a.DB.ExecContext(ctx, `INSERT INTO ts_bot_channels
		(bot_id,chat_id,username,title,enabled,created_at,updated_at) VALUES(?,?,?,?,?,?,?)
		ON DUPLICATE KEY UPDATE username=VALUES(username),title=VALUES(title),
		enabled=VALUES(enabled),last_error='',updated_at=VALUES(updated_at)`,
		botID, chatID, strings.ToLower(str(chat["username"])), clip(str(chat["title"]), 255), enabled, now(), now())
	if err != nil {
		return nil, err
	}
	if enabled {
		if _, err = a.saveChannelPermissions(ctx, botID, chat, member); err != nil {
			return nil, err
		}
	}
	return Row{"bot_id": botID, "chat_id": chatID, "username": chat["username"], "title": chat["title"], "enabled": enabled, "notice_seconds": 5}, nil
}

func (a *App) ChannelIngestionStatus(ctx context.Context, target string) (Row, error) {
	target, err := channelTargetUsername(target)
	if err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	credentials, err := a.botCredentials()
	if err != nil {
		return nil, err
	}
	channel, err := one(a.DB, `SELECT bot_id,chat_id,username,title,enabled,last_error,
		status,ingestion_ready,rights_checked_at,missing_rights
		FROM ts_bot_channels WHERE bot_id=? AND username=?`,
		botCredentialID(credentials), target)
	if err != nil {
		return nil, err
	}
	if channel == nil {
		return Row{"configured": false, "username": target}, nil
	}
	posts, err := query(a.DB, `SELECT message_id,resource_id,notice_message_id,notice_state,last_error,created_at
		FROM ts_bot_channel_posts WHERE bot_id=? AND chat_id=? ORDER BY id DESC LIMIT 10`,
		channel["bot_id"], channel["chat_id"])
	if err != nil {
		return nil, err
	}
	return Row{"configured": true, "channel": channel, "recent_posts": posts,
		"notice_worker": a.workerState("channel_notices")}, nil
}
