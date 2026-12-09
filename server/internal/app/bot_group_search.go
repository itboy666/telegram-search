package app

const groupSearchDisabledMessage = "本群搜索已关闭，请联系群管理员开启。"

// Missing rows retain the historical default. Permission readiness is a
// separate capability and must never overwrite the administrator's choice.
func groupSearchEnabled(group Row) bool {
	value, exists := group["search_enabled"]
	return !exists || boolean(value)
}

// The web form may submit unchanged moderation fields alongside the switch.
// Existing moderation requirements must not prevent changing only search.
func groupSearchOnlyChange(group, values Row) bool {
	if _, exists := values["search_enabled"]; !exists {
		return false
	}
	for key, value := range values {
		if key != "search_enabled" && str(value) != str(group[key]) {
			return false
		}
	}
	return true
}

func (a *App) requireGroupSearchEnabled(botID, chatID int64) error {
	if chatID >= 0 {
		return nil
	}
	group, err := one(a.DB, "SELECT search_enabled FROM ts_bot_groups WHERE bot_id=? AND chat_id=?", botID, chatID)
	if err != nil {
		return err
	}
	if !groupSearchEnabled(group) {
		return catalogErr(403, groupSearchDisabledMessage)
	}
	return nil
}

func groupSearchStatus(group Row) string {
	if !groupSearchEnabled(group) {
		return "已关闭"
	}
	if boolean(group["search_ready"]) && str(group["status"]) == "administrator" {
		return "已开启"
	}
	return "开关已开启，等待授权或重新检查权限"
}
