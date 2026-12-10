package app

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"unicode"
)

func (a *App) registerGroupAutoReplies() {
	const base = "/admin/api/bot-groups/{id}/replies"
	a.Handle("GET "+base, "admin", "group_replies.read", false, func(w http.ResponseWriter, r *http.Request, id *Identity) {
		groupID := integer(r.PathValue("id"))
		group, err := groupReplyGroup(a.DB, groupID, false)
		if err != nil {
			Error(w, err)
			return
		}
		items, err := query(a.DB, "SELECT * FROM ts_bot_group_reply_rules WHERE group_id=? ORDER BY id LIMIT ?", groupID, groupReplyRuleLimit)
		if err != nil {
			Error(w, err)
			return
		}
		for i, item := range items {
			items[i] = id.Access.Project("group_replies", item)
		}
		response := Row{"items": items, "total": len(items)}
		if catalogReadable(id.Access, "bot_groups", "keyword_replies_enabled") {
			response["enabled"] = boolean(group["keyword_replies_enabled"])
		}
		JSON(w, response)
	})
	store := func(w http.ResponseWriter, r *http.Request, id *Identity) {
		var ruleID int64
		if value := r.PathValue("ruleID"); value != "" {
			ruleID = integer(value)
			if ruleID <= 0 {
				Fail(w, 404, "本群没有这条关键词回复。")
				return
			}
		}
		input, err := Body(r)
		if err == nil {
			err = id.Access.CheckWrite("group_replies", input)
		}
		if err != nil {
			Error(w, err)
			return
		}
		saved, err := a.saveGroupReply(integer(r.PathValue("id")), ruleID, id.ID, 0, input)
		if err != nil {
			Error(w, err)
			return
		}
		JSON(w, id.Access.Project("group_replies", saved))
	}
	a.Handle("POST "+base, "admin", "group_replies.create", true, store)
	a.Handle("POST "+base+"/{ruleID}", "admin", "group_replies.update", true, store)
	a.Handle("DELETE "+base+"/{ruleID}", "admin", "group_replies.delete", true, func(w http.ResponseWriter, r *http.Request, id *Identity) {
		if err := a.deleteGroupReply(integer(r.PathValue("id")), integer(r.PathValue("ruleID")), id.ID, 0); err != nil {
			Error(w, err)
			return
		}
		JSON(w, Row{"deleted": true})
	})
}

const groupAutoReplyHelp = "关键词自动回复\n\n" +
	"① /autoreply on 开启，/autoreply off 暂停\n" +
	"② /autoreply add 关键词 | 回复内容（默认模糊匹配）\n" +
	"   /autoreply add exact 关键词 | 回复内容（精准匹配）\n" +
	"③ /autoreply list 查看规则，可在命令末尾加页码\n" +
	"④ /autoreply edit 编号 fuzzy 关键词 | 回复内容\n" +
	"⑤ /autoreply enable 编号 启用，/autoreply disable 编号 停用\n" +
	"⑥ /autoreply delete 编号 删除\n\n" +
	"模糊匹配检测消息中是否包含关键词，精准匹配要求整条消息一致。关闭群搜索后，自动回复仍可独立运行。"

func groupReplyCommandWord(arg string) (string, string) {
	arg = strings.TrimSpace(arg)
	if n := strings.IndexFunc(arg, unicode.IsSpace); n >= 0 {
		return arg[:n], strings.TrimSpace(arg[n:])
	}
	return arg, ""
}

func groupReplyCommandInput(arg string) (Row, error) {
	mode, keyword := groupReplyCommandWord(arg)
	if mode != "exact" && mode != "fuzzy" {
		mode, keyword = "fuzzy", arg
	}
	keyword, content, ok := strings.Cut(keyword, "|")
	if !ok {
		return nil, catalogErr(422, "请用 | 隔开关键词与回复内容。例如 /autoreply add 帮助 | 请查看置顶消息。")
	}
	return Row{"keyword": strings.TrimSpace(keyword), "match_mode": mode, "content": strings.TrimSpace(content)}, nil
}

func (a *App) groupAutoReplyCommand(ctx context.Context, m Row, botID int64, arg string) error {
	chat, user := object(m["chat"]), object(m["from"])
	group, err := a.groupAutomationActor(ctx, botID, chat, user)
	if err != nil {
		return err
	}
	groupID, userID := integer(group["id"]), integer(user["id"])
	if err := a.RateLimit(fmt.Sprintf("group-reply-config:%d:%d:%d", botID, integer(chat["id"]), userID), 20, 60); err != nil {
		return err
	}
	action, rest := groupReplyCommandWord(arg)
	text := groupAutoReplyHelp
	switch action {
	case "", "help":
		text += fmt.Sprintf("\n本群最多配置 %d 条规则。", groupReplyRuleLimit)
	case "list":
		page := 1
		if rest != "" {
			page, err = strconv.Atoi(rest)
			if err != nil || page < 1 || page > (groupReplyRuleLimit+9)/10 {
				return catalogErr(422, "请输入有效页码。")
			}
		}
		text, err = a.groupReplyCommandList(group, page)
	case "on", "off":
		if rest != "" {
			return catalogErr(422, "请使用 /autoreply on 或 /autoreply off。")
		}
		enabled := action == "on"
		_, err = a.saveGroupSettings(groupID, Row{"keyword_replies_enabled": enabled}, 0, userID)
		text = "关键词自动回复" + groupPanelState(enabled) + "。"
	case "add", "edit", "delete", "enable", "disable":
		text, err = a.changeGroupReplyCommand(groupID, userID, action, rest)
	default:
		return catalogErr(422, "请输入 /autoreply 查看关键词回复命令。")
	}
	if err != nil {
		return err
	}
	params := catalogMerge(replyContext(m), Row{"chat_id": chat["id"], "text": text, "link_preview_options": Row{"is_disabled": true}})
	return a.sendGroupPanelMessage(ctx, botID, params)
}

func (a *App) groupReplyCommandList(group Row, page int) (string, error) {
	const pageSize = 10
	rows, err := query(a.DB, `SELECT id,keyword,match_mode,enabled FROM ts_bot_group_reply_rules
		WHERE group_id=? ORDER BY id LIMIT ? OFFSET ?`, group["id"], pageSize+1, (page-1)*pageSize)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	fmt.Fprintf(&out, "关键词自动回复 · %s\n第 %d 页\n", groupPanelState(boolean(group["keyword_replies_enabled"])), page)
	more := len(rows) > pageSize
	for _, rule := range rows[:min(len(rows), pageSize)] {
		mode := "模糊"
		if str(rule["match_mode"]) == "exact" {
			mode = "精准"
		}
		fmt.Fprintf(&out, "\n#%d　%s · %s · %s", integer(rule["id"]), clip(str(rule["keyword"]), 75), mode, groupPanelState(boolean(rule["enabled"])))
	}
	if len(rows) == 0 {
		out.WriteString("\n本页暂无规则。")
	}
	if more {
		fmt.Fprintf(&out, "\n\n下一页 /autoreply list %d", page+1)
	}
	if page > 1 {
		fmt.Fprintf(&out, "\n上一页 /autoreply list %d", page-1)
	}
	return out.String(), nil
}

func (a *App) changeGroupReplyCommand(groupID, userID int64, action, rest string) (string, error) {
	var ruleID int64
	var err error
	if action != "add" {
		var id string
		id, rest = groupReplyCommandWord(rest)
		ruleID, err = strconv.ParseInt(id, 10, 64)
		if err != nil || ruleID <= 0 {
			return "", catalogErr(422, "请输入规则编号，可用 /autoreply list 查看。")
		}
		if action != "edit" && rest != "" {
			return "", catalogErr(422, "请在命令后填写一个规则编号。")
		}
	}
	var input Row
	switch action {
	case "delete":
		err = a.deleteGroupReply(groupID, ruleID, 0, userID)
		return fmt.Sprintf("关键词回复 #%d 已删除。", ruleID), err
	case "enable", "disable":
		enabled := action == "enable"
		_, err = a.saveGroupReply(groupID, ruleID, 0, userID, Row{"enabled": enabled})
		return fmt.Sprintf("关键词回复 #%d %s。", ruleID, groupPanelState(enabled)), err
	case "add", "edit":
		input, err = groupReplyCommandInput(rest)
		if err != nil {
			return "", err
		}
	}
	saved, err := a.saveGroupReply(groupID, ruleID, 0, userID, input)
	return fmt.Sprintf("关键词回复 #%d 已保存。", integer(saved["id"])), err
}
