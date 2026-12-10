package app

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

const (
	groupAnnouncementModule = "group_announcements"
	groupAnnouncementTable  = "bot_group_announcements"
	groupAnnouncementFields = "title content enabled schedule_type interval_minutes daily_time"
)

func groupAnnouncementLimit(db Queryer, group Row) (int64, error) {
	if group["announcement_limit"] != nil {
		return integer(group["announcement_limit"]), nil
	}
	setting, err := one(db, "SELECT value FROM ts_settings WHERE name=?", settingGroupAnnouncementFreeLimit)
	if err != nil {
		return 0, err
	}
	if setting != nil {
		if n, err := strconv.ParseInt(str(setting["value"]), 10, 64); err == nil && n >= 0 && n <= maxGroupAnnouncementLimit {
			return n, nil
		}
	}
	return defaultGroupAnnouncementFreeLimit, nil
}

func (a *App) groupAnnouncementList(group Row) (Row, error) {
	tasks, err := query(a.DB, `SELECT id,group_id,title,content,enabled,schedule_type,interval_minutes,daily_time,
		next_run_at,last_sent_at,last_error,created_at,updated_at FROM ts_bot_group_announcements WHERE group_id=? ORDER BY id`, group["id"])
	if err != nil {
		return nil, err
	}
	limit, err := groupAnnouncementLimit(a.DB, group)
	if err != nil {
		return nil, err
	}
	return Row{"items": tasks, "total": len(tasks), "limit": limit, "enabled": boolean(group["announcements_enabled"])}, nil
}

func validateGroupAnnouncement(values Row) (Row, error) {
	fieldError := func(key, text string) (Row, error) {
		return nil, &DomainError{Status: 422, Message: text, Fields: map[string]string{key: text}}
	}
	title, err := catalogText(values["title"], 80, true)
	if err != nil {
		return fieldError("title", "请填写 1–80 字的任务标题。")
	}
	content, err := catalogText(values["content"], 3500, true)
	if err != nil || strings.ContainsRune(content, '\x00') || len(utf16.Encode([]rune(content))) > 3500 {
		return fieldError("content", "请填写 1–3500 字的群发内容，部分表情计为两个字符。")
	}
	enabled, err := catalogFlag(values["enabled"])
	if err != nil {
		return fieldError("enabled", "请选择有效的任务启用状态。")
	}
	scheduleType := str(values["schedule_type"])
	if scheduleType != "daily" && scheduleType != "interval" {
		return fieldError("schedule_type", "请选择每天固定时间或间隔发送。")
	}
	interval, err := strconv.ParseInt(str(values["interval_minutes"]), 10, 64)
	if err != nil || interval < 5 || interval > 10080 {
		return fieldError("interval_minutes", "间隔须为 5–10080 分钟的整数。")
	}
	daily := str(values["daily_time"])
	if scheduleType == "daily" || daily != "" {
		clock, err := time.Parse("15:04", daily)
		if err != nil || clock.Format("15:04") != daily {
			return fieldError("daily_time", "发送时间须为北京时间 24 小时制，如 09:00。")
		}
	}
	return Row{
		"title": title, "content": content, "enabled": enabled, "schedule_type": scheduleType,
		"interval_minutes": interval, "daily_time": daily,
	}, nil
}

func nextGroupAnnouncement(task Row, after time.Time) time.Time {
	after = after.In(location)
	if str(task["schedule_type"]) == "daily" {
		clock, _ := time.Parse("15:04", str(task["daily_time"]))
		next := time.Date(after.Year(), after.Month(), after.Day(), clock.Hour(), clock.Minute(), 0, 0, location)
		if !next.After(after) {
			next = next.AddDate(0, 0, 1)
		}
		return next
	}
	return after.Add(time.Duration(integer(task["interval_minutes"])) * time.Minute).Truncate(time.Second)
}

func groupAnnouncementRunValues(task Row, enabled bool, at time.Time) Row {
	values := Row{"next_run_at": nil, "ready_at": nil, "lease_token": nil, "retry_count": 0}
	if enabled && boolean(task["enabled"]) {
		next := nextGroupAnnouncement(task, at)
		values["next_run_at"], values["ready_at"] = cDate(next), next.UnixMilli()
	}
	return values
}

// saveGroupSettings calls this with the group row locked. Keep group switches
// and the runnable index consistent in the same transaction.
func groupAnnouncementSetGroupEnabled(tx *sql.Tx, groupID int64, enabled bool) error {
	if !enabled {
		_, err := tx.Exec(`UPDATE ts_bot_group_announcements SET next_run_at=NULL,ready_at=NULL,lease_token=NULL,retry_count=0
			WHERE group_id=?`, groupID)
		return err
	}
	tasks, err := query(tx, `SELECT id,enabled,schedule_type,interval_minutes,daily_time FROM ts_bot_group_announcements
		WHERE group_id=? AND enabled=1 FOR UPDATE`, groupID)
	if err != nil {
		return err
	}
	at := time.Now()
	for _, task := range tasks {
		if err := catalogUpdate(tx, groupAnnouncementTable, integer(task["id"]), groupAnnouncementRunValues(task, true, at)); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) saveGroupAnnouncement(groupID, taskID int64, body Row, actor, telegramActor int64, createKey string) (Row, error) {
	if err := catalogOnly(body, groupAnnouncementFields); err != nil {
		return nil, err
	}
	return cTx(a, func(tx *sql.Tx) (Row, error) {
		group, err := one(tx, `SELECT id,bot_id,announcement_limit,announcements_enabled FROM ts_bot_groups WHERE id=? FOR UPDATE`, groupID)
		if err != nil {
			return nil, err
		}
		if group == nil {
			return nil, catalogErr(404, "群记录不存在。")
		}
		record := Row{"enabled": 1, "schedule_type": "interval", "interval_minutes": 60, "daily_time": ""}
		if taskID > 0 {
			record, err = groupAnnouncementRecord(tx, groupID, taskID)
			if err != nil {
				return nil, err
			}
		} else {
			if createKey != "" {
				existing, err := one(tx, "SELECT * FROM ts_bot_group_announcements WHERE group_id=? AND create_key=?", groupID, createKey)
				if err != nil || existing != nil {
					return existing, err
				}
			}
			count, err := cCount(tx, "SELECT COUNT(*) FROM ts_bot_group_announcements WHERE group_id=?", groupID)
			if err != nil {
				return nil, err
			}
			limit, err := groupAnnouncementLimit(tx, group)
			if err != nil {
				return nil, err
			}
			if count >= limit {
				return nil, catalogErr(409, fmt.Sprintf("本群定时任务额度为 %d 条，停用的任务也计入额度。", limit))
			}
		}
		values, err := validateGroupAnnouncement(catalogMerge(record, body))
		if err != nil {
			return nil, err
		}
		at := time.Now()
		values["updated_at"] = cDate(at)
		action := "编辑群定时消息"
		if taskID > 0 {
			for _, key := range []string{"enabled", "schedule_type", "interval_minutes", "daily_time"} {
				if str(values[key]) != str(record[key]) {
					values = catalogMerge(values, groupAnnouncementRunValues(values, boolean(group["announcements_enabled"]), at))
					break
				}
			}
			if err = catalogUpdate(tx, groupAnnouncementTable, taskID, values); err != nil {
				return nil, err
			}
		} else {
			values = catalogMerge(values, groupAnnouncementRunValues(values, boolean(group["announcements_enabled"]), at))
			values["group_id"], values["bot_id"], values["created_at"] = groupID, group["bot_id"], cDate(at)
			if createKey != "" {
				values["create_key"] = createKey
			}
			taskID, err = catalogInsert(tx, groupAnnouncementTable, values)
			if err != nil {
				return nil, err
			}
			action = "新增群定时消息"
		}
		if err = catalogAudit(tx, actor, action, fmt.Sprintf("群记录 #%d，任务 #%d，Telegram 管理员 %d", groupID, taskID, telegramActor)); err != nil {
			return nil, err
		}
		return groupAnnouncementRecord(tx, groupID, taskID)
	})
}

func groupAnnouncementRecord(db Queryer, groupID, taskID int64) (Row, error) {
	row, err := one(db, "SELECT * FROM ts_bot_group_announcements WHERE group_id=? AND id=?", groupID, taskID)
	if err != nil {
		return nil, err
	}
	if row == nil {
		return nil, catalogErr(404, "本群的定时任务不存在。")
	}
	return row, nil
}

func (a *App) deleteGroupAnnouncement(groupID, taskID, actor, telegramActor int64) error {
	_, err := cTx(a, func(tx *sql.Tx) (Row, error) {
		group, err := one(tx, "SELECT id FROM ts_bot_groups WHERE id=? FOR UPDATE", groupID)
		if err != nil {
			return nil, err
		}
		if group == nil {
			return nil, catalogErr(404, "群记录不存在。")
		}
		res, err := tx.Exec("DELETE FROM ts_bot_group_announcements WHERE group_id=? AND id=?", groupID, taskID)
		if err != nil {
			return nil, err
		}
		count, err := res.RowsAffected()
		if err != nil {
			return nil, err
		}
		if count == 0 {
			return nil, catalogErr(404, "本群的定时任务不存在。")
		}
		err = catalogAudit(tx, actor, "删除群定时消息", fmt.Sprintf("群记录 #%d，任务 #%d，Telegram 管理员 %d", groupID, taskID, telegramActor))
		return nil, err
	})
	return err
}

func (a *App) registerGroupAnnouncements() {
	const path = "/admin/api/bot-groups/{id}/announcements"
	a.Handle("GET "+path, "admin", groupAnnouncementModule+".read", false, func(w http.ResponseWriter, r *http.Request, id *Identity) {
		group, err := one(a.DB, "SELECT id,announcement_limit,announcements_enabled FROM ts_bot_groups WHERE id=?", integer(r.PathValue("id")))
		if err != nil {
			Error(w, err)
			return
		}
		if group == nil {
			Fail(w, 404, "群记录不存在。")
			return
		}
		result, err := a.groupAnnouncementList(group)
		if err != nil {
			Error(w, err)
			return
		}
		rows := result["items"].([]Row)
		for i, row := range rows {
			rows[i] = id.Access.Project(groupAnnouncementModule, row)
		}
		if !catalogReadable(id.Access, groupAnnouncementModule, "quota_limit") {
			delete(result, "limit")
		}
		if !catalogReadable(id.Access, "bot_groups", "announcements_enabled") {
			delete(result, "enabled")
		}
		JSON(w, result)
	})
	save := func(w http.ResponseWriter, r *http.Request, id *Identity, taskID int64) {
		body, err := Body(r)
		if err == nil {
			err = id.Access.CheckWrite(groupAnnouncementModule, body)
		}
		if err != nil {
			Error(w, err)
			return
		}
		row, err := a.saveGroupAnnouncement(integer(r.PathValue("id")), taskID, body, id.ID, 0, "")
		catalogReply(w, id.Access.Project(groupAnnouncementModule, row), err)
	}
	a.Handle("POST "+path, "admin", groupAnnouncementModule+".create", true, func(w http.ResponseWriter, r *http.Request, id *Identity) {
		save(w, r, id, 0)
	})
	a.Handle("POST "+path+"/{taskID}", "admin", groupAnnouncementModule+".update", true, func(w http.ResponseWriter, r *http.Request, id *Identity) {
		taskID := integer(r.PathValue("taskID"))
		if taskID <= 0 {
			Fail(w, 404, "本群的定时任务不存在。")
			return
		}
		save(w, r, id, taskID)
	})
	a.Handle("DELETE "+path+"/{taskID}", "admin", groupAnnouncementModule+".delete", true, func(w http.ResponseWriter, r *http.Request, id *Identity) {
		err := a.deleteGroupAnnouncement(integer(r.PathValue("id")), integer(r.PathValue("taskID")), id.ID, 0)
		catalogReply(w, Row{"deleted": true}, err)
	})
}

const groupAnnouncementCommandHelp = "群定时消息\n\n/schedule list [页码] 查看任务，每页 10 条\n/schedule on 开启本群定时消息\n/schedule off 暂停本群定时消息\n/schedule add daily 09:00 | 标题 | 消息内容\n/schedule add interval 60 | 标题 | 消息内容\n/schedule edit 任务编号 daily 09:00 | 标题 | 消息内容\n/schedule edit 任务编号 interval 60 | 标题 | 消息内容\n/schedule enable 任务编号\n/schedule disable 任务编号\n/schedule delete 任务编号\n\n固定时间使用北京时间。间隔单位为分钟。"

func groupAnnouncementCommandInput(text string) (Row, error) {
	parts := strings.SplitN(text, "|", 3)
	spec := strings.Fields(parts[0])
	if len(parts) != 3 || len(spec) != 2 {
		return nil, catalogErr(422, "请填写 daily 09:00 | 标题 | 内容 或 interval 60 | 标题 | 内容。")
	}
	scheduleType := strings.ToLower(spec[0])
	if scheduleType != "daily" && scheduleType != "interval" {
		return nil, catalogErr(422, "发送方式须为 daily 或 interval。")
	}
	task := Row{"title": parts[1], "content": parts[2], "schedule_type": scheduleType}
	if scheduleType == "daily" {
		task["daily_time"] = spec[1]
	} else {
		task["interval_minutes"] = spec[1]
	}
	return task, nil
}

func (a *App) groupAnnouncementCommandList(group Row, page int64) (string, error) {
	const pageSize = 10
	total, err := cCount(a.DB, "SELECT COUNT(*) FROM ts_bot_group_announcements WHERE group_id=?", group["id"])
	if err != nil {
		return "", err
	}
	pages := max(int64(1), (total+pageSize-1)/pageSize)
	if page < 1 || page > pages {
		return "", catalogErr(422, fmt.Sprintf("任务页码须为 1–%d。", pages))
	}
	limit, err := groupAnnouncementLimit(a.DB, group)
	if err != nil {
		return "", err
	}
	tasks, err := query(a.DB, `SELECT id,title,enabled,schedule_type,interval_minutes,daily_time
		FROM ts_bot_group_announcements WHERE group_id=? ORDER BY id LIMIT ? OFFSET ?`, group["id"], pageSize, (page-1)*pageSize)
	if err != nil {
		return "", err
	}
	message := fmt.Sprintf("群定时消息 %s\n任务额度 %d/%d · 第 %d/%d 页", groupPanelState(boolean(group["announcements_enabled"])), total, limit, page, pages)
	for _, task := range tasks {
		timing := fmt.Sprintf("每 %d 分钟", integer(task["interval_minutes"]))
		if str(task["schedule_type"]) == "daily" {
			timing = "每天 " + str(task["daily_time"])
		}
		message += fmt.Sprintf("\n#%d %s · %s · %s", integer(task["id"]), clip(str(task["title"]), 34), timing, groupPanelState(boolean(task["enabled"])))
	}
	if len(tasks) == 0 {
		message += "\n尚未添加任务。发送 /schedule 查看设置方式。"
	}
	if page < pages {
		message += fmt.Sprintf("\n\n下一页 /schedule list %d", page+1)
	}
	if page > 1 {
		message += fmt.Sprintf("\n上一页 /schedule list %d", page-1)
	}
	return message, nil
}

func (a *App) groupAnnouncementCommand(ctx context.Context, m Row, botID int64, arg string) error {
	chat, user := object(m["chat"]), object(m["from"])
	group, err := a.groupAutomationActor(ctx, botID, chat, user)
	if err != nil {
		return err
	}
	groupID, actor := integer(group["id"]), integer(user["id"])
	action, rest := groupReplyCommandWord(arg)
	action = strings.ToLower(action)
	var message string
	switch action {
	case "", "help":
		if rest != "" {
			return catalogErr(422, "请发送 /schedule 查看设置说明。")
		}
		message = groupAnnouncementCommandHelp
	case "list":
		page := int64(1)
		if rest != "" {
			page, err = strconv.ParseInt(rest, 10, 64)
			if err != nil || page < 1 {
				return catalogErr(422, "请填写有效页码，例如 /schedule list 2。")
			}
		}
		message, err = a.groupAnnouncementCommandList(group, page)
		if err != nil {
			return err
		}
	case "on", "off":
		if rest != "" {
			return catalogErr(422, "请使用 /schedule on 或 /schedule off。")
		}
		enabled := action == "on"
		if _, err = a.saveGroupSettings(groupID, Row{"announcements_enabled": integer(enabled)}, 0, actor); err != nil {
			return err
		}
		message = "群定时消息" + groupPanelState(enabled) + "。"
	case "add", "edit":
		var taskID int64
		if action == "edit" {
			var rawID string
			rawID, rest = groupReplyCommandWord(rest)
			taskID, err = strconv.ParseInt(rawID, 10, 64)
			if err != nil || taskID <= 0 {
				return catalogErr(422, "请使用 /schedule edit 任务编号 daily 09:00 | 标题 | 内容。")
			}
		}
		task, err := groupAnnouncementCommandInput(rest)
		if err != nil {
			return err
		}
		createKey := ""
		if taskID == 0 {
			createKey = hash("group-announcement:" + str(m["message_id"]))
		}
		record, err := a.saveGroupAnnouncement(groupID, taskID, task, 0, actor, createKey)
		if err != nil {
			return err
		}
		verb := "创建"
		if taskID > 0 {
			verb = "更新"
		}
		message = fmt.Sprintf("已%s定时任务 #%d。群定时消息%s。", verb, integer(record["id"]), groupPanelState(boolean(group["announcements_enabled"])))
	case "enable", "disable", "delete":
		taskID, err := strconv.ParseInt(strings.TrimSpace(rest), 10, 64)
		if err != nil || taskID <= 0 {
			return catalogErr(422, "请填写有效的任务编号，可发送 /schedule list 查看。")
		}
		if action == "delete" {
			if err = a.deleteGroupAnnouncement(groupID, taskID, 0, actor); err != nil {
				return err
			}
			message = fmt.Sprintf("任务 #%d 已移除。", taskID)
		} else {
			enabled := action == "enable"
			if _, err = a.saveGroupAnnouncement(groupID, taskID, Row{"enabled": enabled}, 0, actor, ""); err != nil {
				return err
			}
			message = fmt.Sprintf("任务 #%d %s。", taskID, groupPanelState(enabled))
		}
	default:
		return catalogErr(422, "请发送 /schedule 查看定时消息的设置命令。")
	}
	return a.sendGroupPanelMessage(ctx, botID, catalogMerge(replyContext(m), Row{
		"chat_id": chat["id"], "text": message, "link_preview_options": Row{"is_disabled": true},
	}))
}
