package app

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

func telegramChatMetadataURL(chat Row) string {
	if username := strings.ToLower(strings.TrimSpace(str(chat["username"]))); userNamePattern.MatchString(username) {
		return "https://t.me/" + username
	}
	if invite, ok := telegramInviteURL(str(chat["invite_link"])); ok {
		return invite
	}
	return ""
}

func chatRefreshResourceAllowed(resource Row, kind string) bool {
	return resource != nil && str(resource["status"]) == "published" &&
		(str(resource["type"]) == kind || str(resource["type"]) == "other")
}

// Numeric Telegram chat identity is authoritative. A stored URL binding is
// valid only while the resource still has that exact URL hash.
func (a *App) refreshTelegramChatMetadata(ctx context.Context, job Row) (Row, error) {
	botID, chatID := integer(job["bot_id"]), integer(job["chat_id"])
	if botID <= 0 || chatID >= 0 || integer(job["id"]) <= 0 || str(job["lease_token"]) == "" {
		return nil, catalogErr(422, "资料更新任务无效。")
	}
	binding, err := one(a.DB, "SELECT * FROM ts_telegram_chat_resources WHERE chat_id=?", chatID)
	if err != nil {
		return nil, err
	}
	var snapshot Row
	bound := false
	if binding != nil {
		snapshot, err = one(a.DB, "SELECT * FROM ts_resources WHERE id=?", binding["resource_id"])
		if err != nil {
			return nil, err
		}
		bound = snapshot != nil && str(snapshot["url_hash"]) == str(binding["bound_url_hash"])
	}
	if !bound {
		snapshot = nil
		if hint := str(job["hint_url"]); hint != "" {
			snapshot, err = one(a.DB, "SELECT * FROM ts_resources WHERE url_hash=?", hash(hint))
			if err != nil {
				return nil, err
			}
		}
	}
	chat, err := a.telegramForBot(ctx, botID, "getChat", Row{"chat_id": chatID})
	if err != nil {
		return nil, err
	}
	kind := str(chat["type"])
	if integer(chat["id"]) != chatID || (kind != "channel" && kind != "group" && kind != "supergroup") ||
		(kind == "channel") != (str(job["chat_type"]) == "channel") {
		return nil, catalogErr(422, "Telegram 返回的群组或频道身份不一致。")
	}
	resourceKind := "group"
	if kind == "channel" {
		resourceKind = "channel"
	}
	currentURL := telegramChatMetadataURL(chat)
	if currentURL == "" {
		return nil, catalogErr(404, "当前群组或频道没有可匹配的已收录链接，请先提交收录。")
	}
	_, currentPrivate := telegramInviteURL(currentURL)
	if !bound && (snapshot == nil || str(snapshot["url_hash"]) != hash(currentURL)) {
		// An old username hint cannot establish identity after a transfer.
		snapshot, err = one(a.DB, "SELECT * FROM ts_resources WHERE url_hash=?", hash(currentURL))
		if err != nil {
			return nil, err
		}
	}
	if !chatRefreshResourceAllowed(snapshot, resourceKind) {
		return nil, catalogErr(404, "未找到当前群组或频道已发布的收录记录；待审核、封禁或未收录的链接不会自动发布。")
	}
	oldURL := str(snapshot["url"])
	_, oldPrivate := telegramInviteURL(oldURL)
	newURL := oldURL
	if bound && !oldPrivate && currentPrivate {
		return nil, catalogErr(409, "当前群组或频道已转为私人，请在后台核对收录链接。")
	}
	// A private invitation is never replaced with a newly generated invite.
	// A bound public resource can follow its numeric chat's public rename.
	if !oldPrivate && !currentPrivate {
		newURL = currentURL
	}
	member, err := a.telegramForBot(ctx, botID, "getChatMember", Row{"chat_id": chatID, "user_id": botID})
	if err != nil {
		return nil, err
	}
	var missing []string
	if kind == "channel" {
		missing = channelAdminMissingRights(member)
	} else {
		missing = groupAdminMissingRights(chat, member)
	}
	if len(missing) > 0 {
		return nil, catalogErr(403, "机器人管理权限不足，资料更新已暂停："+strings.Join(missing, "、"))
	}
	count, err := a.telegramForBot(ctx, botID, "getChatMemberCount", Row{"chat_id": chatID})
	if err != nil {
		return nil, err
	}
	members := integer(count["ok"])
	_, invalidBoolean := count["ok"].(bool)
	if count["ok"] == nil || invalidBoolean || members < 0 || str(count["ok"]) != fmt.Sprint(members) {
		return nil, fmt.Errorf("Telegram 未返回有效的成员数量")
	}
	title := strings.TrimSpace(str(chat["title"]))
	if title == "" {
		return nil, fmt.Errorf("Telegram 未返回有效的群组或频道名称")
	}
	values := Row{
		"title": clip(title, 180), "description": clip(strings.TrimSpace(str(chat["description"])), 5000),
		"members": members, "type": resourceKind, "url": newURL, "url_hash": hash(newURL),
	}
	return a.catalogTransaction(func(tx *sql.Tx) (Row, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		lease, err := one(tx, "SELECT state,lease_token,lease_until FROM ts_bot_chat_refresh_jobs WHERE id=? AND bot_id=? FOR UPDATE", job["id"], botID)
		if err != nil {
			return nil, err
		}
		if lease == nil || str(lease["state"]) != "running" || str(lease["lease_token"]) != str(job["lease_token"]) ||
			integer(lease["lease_until"]) <= time.Now().UnixMilli() {
			return nil, errChatMetadataRefreshLeaseLost
		}
		// Do not let a delayed getChatMember response overwrite a newer
		// my_chat_member revocation. The metadata worker never writes the
		// shared permission cache, and checks it again under a row lock.
		permissionQuery := "SELECT status,search_ready AS ready FROM ts_bot_groups WHERE bot_id=? AND chat_id=? FOR UPDATE"
		if kind == "channel" {
			permissionQuery = "SELECT status,ingestion_ready AS ready FROM ts_bot_channels WHERE bot_id=? AND chat_id=? FOR UPDATE"
		}
		permission, err := one(tx, permissionQuery, botID, chatID)
		if err != nil {
			return nil, err
		}
		if permission != nil && (str(permission["status"]) != "administrator" || !boolean(permission["ready"])) {
			return nil, catalogErr(403, "机器人管理权限已变化，已取消本次资料更新。")
		}
		currentBinding, err := one(tx, "SELECT * FROM ts_telegram_chat_resources WHERE chat_id=? FOR UPDATE", chatID)
		if err != nil {
			return nil, err
		}
		if bound && (currentBinding == nil || str(currentBinding["resource_id"]) != str(binding["resource_id"]) ||
			str(currentBinding["bound_url_hash"]) != str(binding["bound_url_hash"])) {
			return nil, catalogErr(409, "群组或频道的收录绑定已更新，请重新提交更新请求。")
		}
		if !bound && currentBinding != nil && (binding == nil ||
			str(currentBinding["resource_id"]) != str(binding["resource_id"]) || str(currentBinding["bound_url_hash"]) != str(binding["bound_url_hash"])) {
			return nil, catalogErr(409, "群组或频道已建立其他收录绑定，请稍后重试。")
		}
		if err = catalogLock(tx, str(snapshot["url_hash"]), str(values["url_hash"])); err != nil {
			return nil, err
		}
		current, err := catalogRecord(tx, "resources", integer(snapshot["id"]), true)
		if err != nil {
			return nil, err
		}
		for _, field := range []string{"url_hash", "url", "status", "type", "title", "description", "members", "tags", "updated_at"} {
			if str(current[field]) != str(snapshot[field]) {
				return nil, catalogErr(409, "资源在更新期间已被修改，请稍后重新发送 /update。")
			}
		}
		if !chatRefreshResourceAllowed(current, resourceKind) {
			return nil, catalogErr(409, "收录状态已变化，已取消资料更新。")
		}
		if newURL != oldURL {
			if err = catalogAvailable(tx, hash(newURL), integer(current["id"]), 0); err != nil {
				return nil, err
			}
		}
		values["tags"] = catalogMetadataTags(str(values["title"]), str(values["description"]), str(current["tags"]))
		changes := Row{}
		for key, value := range values {
			if str(value) != str(current[key]) {
				changes[key] = value
			}
		}
		resourceID := integer(current["id"])
		if len(changes) > 0 {
			changes["updated_at"] = now()
			if err = catalogUpdate(tx, "resources", resourceID, changes); err != nil {
				return nil, err
			}
			if err = updateResourceSearchTerms(tx, resourceID, catalogMerge(current, changes), true); err != nil {
				return nil, err
			}
			if err = catalogAudit(tx, 0, "Telegram 排队更新资料", fmt.Sprintf("资源 #%d · 群/频道 %d · 任务 #%d", resourceID, chatID, integer(job["id"]))); err != nil {
				return nil, err
			}
		}
		if _, err = tx.Exec(`INSERT INTO ts_telegram_chat_resources(chat_id,resource_id,bound_url_hash,updated_at)
			VALUES(?,?,?,?) ON DUPLICATE KEY UPDATE resource_id=VALUES(resource_id),bound_url_hash=VALUES(bound_url_hash),updated_at=VALUES(updated_at)`,
			chatID, resourceID, hash(newURL), now()); err != nil {
			return nil, err
		}
		return Row{"resource_id": resourceID, "updated": len(changes) > 0}, nil
	})
}
