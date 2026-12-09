package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

const botChatUpdateNoticePrefix = "【资料更新】"

func botChatUpdateCommand(text string) (target, argument string, matched bool) {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return "", "", false
	}
	head := strings.SplitN(fields[0], "@", 2)
	if !strings.EqualFold(head[0], "/update") {
		return "", "", false
	}
	if len(head) == 2 {
		target = head[1]
	}
	if len(fields) > 1 {
		argument = strings.Join(fields[1:], " ")
	}
	return target, argument, true
}

// Channel commands are administrator-authored channel posts, not personal
// messages. Forwarded posts, bot posts and edits must not enqueue a refresh.
func (a *App) channelUpdateCommand(ctx context.Context, message, bot Row, edited bool) (bool, error) {
	target, argument, matched := botChatUpdateCommand(str(message["text"]))
	if !matched {
		return false, nil
	}
	chat := object(message["chat"])
	sender := object(message["sender_chat"])
	from := object(message["from"])
	if edited || str(chat["type"]) != "channel" || integer(chat["id"]) >= 0 ||
		message["forward_origin"] != nil || message["forward_date"] != nil ||
		message["via_bot"] != nil || boolean(from["is_bot"]) || integer(from["id"]) == integer(bot["id"]) ||
		len(sender) > 0 && (integer(sender["id"]) != integer(chat["id"]) || str(sender["type"]) != "channel") ||
		target != "" && !strings.EqualFold(target, str(bot["username"])) {
		return true, nil
	}
	return true, a.botChatUpdate(ctx, message, integer(bot["id"]), argument)
}

func (a *App) botChatUpdate(ctx context.Context, message Row, botID int64, argument string) error {
	return a.botChatUpdateRequest(ctx, message, botID, argument, false)
}

// A freshly authorized button click can reuse an old panel message after the
// cooldown. Ordinary /update deliveries retain their message replay fence.
func (a *App) botChatUpdateFromPanel(ctx context.Context, message Row, botID int64) error {
	return a.botChatUpdateRequest(ctx, message, botID, "", true)
}

func (a *App) botChatUpdateRequest(ctx context.Context, message Row, botID int64, argument string, fromPanel bool) error {
	chat, from := object(message["chat"]), object(message["from"])
	chatID, userID := integer(chat["id"]), integer(from["id"])
	kind := str(chat["type"])
	if kind != "group" && kind != "supergroup" && kind != "channel" {
		return a.botPanelText(ctx, chatID, "请在需要更新资料的群组或频道内发送 /update。", nil)
	}
	if botID <= 0 || chatID >= 0 || integer(message["message_id"]) <= 0 {
		return nil
	}
	// A repeated command must not generate unbounded permission lookups and
	// send/delete requests, even when it eventually merges into one job.
	if a.RateLimit(fmt.Sprintf("chat-update-trigger:%d:%d", botID, chatID), 1, 5) != nil {
		return nil
	}
	if argument != "" {
		return a.botChatUpdateNotice(ctx, message, botID, "直接发送 /update 即可，无需附加参数。")
	}
	if kind == "channel" {
		member, err := a.telegramForBot(ctx, botID, "getChatMember", Row{"chat_id": chatID, "user_id": botID})
		if err != nil {
			return err
		}
		missing, err := a.saveChannelPermissions(ctx, botID, chat, member)
		if err != nil {
			return err
		}
		if len(missing) > 0 {
			if !boolean(member["can_post_messages"]) {
				return nil
			}
			return a.botChatUpdateNotice(ctx, message, botID, channelRightsMessage(strings.Join(missing, "、")))
		}
	} else {
		if userID <= 0 || len(object(message["sender_chat"])) > 0 || boolean(from["is_bot"]) {
			return nil
		}
		member, err := a.telegramForBot(ctx, botID, "getChatMember", Row{"chat_id": chatID, "user_id": userID})
		if err != nil {
			return a.botChatUpdateNotice(ctx, message, botID, "暂时无法确认管理员身份，请稍后重试。")
		}
		group, err := one(a.DB, "SELECT inviter_id FROM ts_bot_groups WHERE bot_id=? AND chat_id=?", botID, chatID)
		if err != nil {
			return err
		}
		inviter := group != nil && integer(group["inviter_id"]) == userID && groupPresent(member)
		if !inviter && str(member["status"]) != "creator" && str(member["status"]) != "administrator" {
			return a.botChatUpdateNotice(ctx, message, botID, "仅邀请机器人入群的人、群主和当前管理员可以更新群资料。")
		}
		if err = a.requireGroupSearchPermissions(ctx, botID, chat); err != nil {
			var domain *DomainError
			if errors.As(err, &domain) {
				return a.botChatUpdateNotice(ctx, message, botID, domain.Message)
			}
			return err
		}
	}
	job, err := a.enqueueChatMetadataRefreshRequest(ctx, botID, chat, userID, integer(message["message_id"]), fromPanel)
	if err != nil {
		return err
	}
	text := "已加入更新队列。\n系统将自动更新名称、人数、简介、关键词和标签。\n仅更新已收录资料。"
	if boolean(job["coalesced"]) {
		text = "已有资料更新任务排队中，无需重复提交。"
	} else if boolean(job["cooldown"]) {
		text = "刚刚已处理更新请求，请稍后再试。"
	}
	return a.botChatUpdateNotice(ctx, message, botID, text)
}

func (a *App) botChatUpdateNotice(ctx context.Context, source Row, botID int64, text string) error {
	chatID, sourceID := integer(object(source["chat"])["id"]), integer(source["message_id"])
	params := catalogMerge(replyContext(source), Row{
		"chat_id": chatID, "text": botChatUpdateNoticePrefix + text + "\n\n本提示将在 10 秒后自动删除。",
		"disable_notification": true, "link_preview_options": Row{"is_disabled": true},
	})
	sent, err := a.telegramForBot(ctx, botID, "sendMessage", params)
	if err != nil {
		return err
	}
	// Only the positively acknowledged bot reply can become a delete target.
	return a.queueBotTransientCleanup(ctx, botID, chatID, integer(sent["message_id"]), sourceID, 10*time.Second)
}
