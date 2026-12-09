package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

const groupRightsCacheSeconds = 60

// Telegram reports administrator privileges separately from its member status.
// Group search only depends on the three moderation actions this bot provides:
// deleting messages, restricting members, and pinning messages.
func groupAdminMissingRights(_ Row, member Row) []string {
	if str(member["status"]) != "administrator" {
		return []string{"管理员身份"}
	}
	required := []struct{ field, label string }{
		{"can_delete_messages", "删除消息"},
		{"can_restrict_members", "封禁或限制成员"},
		{"can_pin_messages", "置顶消息"},
	}
	var missing []string
	for _, right := range required {
		if !boolean(member[right.field]) {
			missing = append(missing, right.label)
		}
	}
	return missing
}

func groupRightsMessage(missing string) string {
	text := "群搜索暂未开启。请群主或管理员将机器人设为管理员，并授予删除消息、封禁成员、置顶消息这三项权限。无需授予添加管理员、修改群资料、管理视频聊天或其他管理权限。"
	if missing != "" {
		text += "\n缺少权限：" + missing
	}
	return text + "\n授权后请在群内重新检查权限。"
}

// Previous releases required unrelated administrator rights. Force those
// cached denials through one live Telegram check after upgrading so old groups
// become searchable without waiting for the normal cache timeout.
func groupRightsCacheNeedsRefresh(missing string) bool {
	for _, obsolete := range []string{
		"管理欢迎消息", "管理群组", "修改群资料", "邀请成员", "管理视频聊天",
		"添加管理员", "管理话题", "管理成员标签", "发布快拍", "编辑快拍", "删除快拍",
	} {
		if strings.Contains(missing, obsolete) {
			return true
		}
	}
	return false
}

func (a *App) saveGroupSearchPermissions(botID int64, chat, member Row) ([]string, error) {
	missing := groupAdminMissingRights(chat, member)
	status := str(member["status"])
	admin := status == "administrator"
	_, err := a.DB.Exec(`UPDATE ts_bot_groups SET status=?,can_delete=?,can_restrict=?,search_ready=?,rights_checked_at=?,missing_rights=?,updated_at=? WHERE bot_id=? AND chat_id=?`,
		status, admin && boolean(member["can_delete_messages"]), admin && boolean(member["can_restrict_members"]),
		len(missing) == 0, time.Now().Unix(), strings.Join(missing, "、"), now(), botID, chat["id"])
	return missing, err
}

// Refresh uses the current Telegram membership rather than trusting the
// inviter, local settings, or a command's advertised Telegram scope.
func (a *App) refreshGroupSearchPermissions(ctx context.Context, botID int64, chat Row) (string, error) {
	chatID := integer(chat["id"])
	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var member Row
	var err error
	if str(chat["type"]) == "" {
		chat, err = a.telegramForBot(checkCtx, botID, "getChat", Row{"chat_id": chatID})
	}
	if err == nil {
		member, err = a.telegramForBot(checkCtx, botID, "getChatMember", Row{"chat_id": chatID, "user_id": botID})
	}
	if err != nil || len(member) == 0 {
		missing := "暂时无法确认机器人权限，请检查机器人仍在群内并重试"
		_, dbErr := a.DB.Exec("UPDATE ts_bot_groups SET search_ready=0,rights_checked_at=?,missing_rights=? WHERE bot_id=? AND chat_id=?", time.Now().Unix(), missing, botID, chatID)
		return missing, dbErr
	}
	missing, err := a.saveGroupSearchPermissions(botID, chat, member)
	return strings.Join(missing, "、"), err
}

func (a *App) requireGroupSearchPermissions(ctx context.Context, botID int64, chat Row) error {
	chatID := integer(chat["id"])
	if chatID >= 0 {
		return nil
	}
	if botID <= 0 {
		return catalogErr(403, groupRightsMessage("无法确认机器人身份"))
	}
	group, err := one(a.DB, "SELECT * FROM ts_bot_groups WHERE bot_id=? AND chat_id=?", botID, chatID)
	if err != nil {
		return err
	}
	if group == nil {
		group, err = a.rememberSecurityGroup(botID, chat, 0)
		if err != nil {
			return err
		}
	}
	checked := integer(group["rights_checked_at"])
	age := time.Now().Unix() - checked
	if checked > 0 && age >= 0 && age < groupRightsCacheSeconds && !groupRightsCacheNeedsRefresh(str(group["missing_rights"])) {
		if boolean(group["search_ready"]) && str(group["status"]) == "administrator" {
			return nil
		}
		return catalogErr(403, groupRightsMessage(str(group["missing_rights"])))
	}
	missing, err := a.refreshGroupSearchPermissions(ctx, botID, chat)
	if err != nil {
		return err
	}
	if missing != "" {
		return catalogErr(403, groupRightsMessage(missing))
	}
	return nil
}

func (a *App) groupSearchPermissionNotice(ctx context.Context, m Row, botID int64, command string, err error) error {
	var notice *DomainError
	if !errors.As(err, &notice) {
		return err
	}
	if command == "" {
		chatID := integer(object(m["chat"])["id"])
		if a.RateLimit(fmt.Sprintf("group-rights-notice:%d:%d", botID, chatID), 1, 60) != nil {
			return nil
		}
	}
	return a.securitySend(ctx, m, notice.Message)
}
