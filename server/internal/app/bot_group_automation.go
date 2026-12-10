package app

import (
	"context"
	"log"
	"strconv"
	"time"
)

const (
	settingGroupAnnouncementFreeLimit = "group_announcement_free_limit"
	defaultGroupAnnouncementFreeLimit = 5
	maxGroupAnnouncementLimit         = 100
)

func parseGroupAnnouncementLimit(value any) (int64, error) {
	if _, ok := value.(bool); ok {
		return 0, catalogErr(422, "定时消息额度须为 0–100 的整数。")
	}
	n, err := strconv.ParseInt(str(value), 10, 64)
	if err != nil || n < 0 || n > maxGroupAnnouncementLimit || str(value) != strconv.FormatInt(n, 10) {
		return 0, catalogErr(422, "定时消息额度须为 0–100 的整数。")
	}
	return n, nil
}

func groupAutomationOnlyChange(group, values Row) bool {
	automation := false
	for key, value := range values {
		switch key {
		case "announcements_enabled", "keyword_replies_enabled", "announcement_limit":
			automation = true
		case "search_enabled":
		default:
			if str(value) != str(group[key]) {
				return false
			}
		}
	}
	return automation
}

func (a *App) groupAutomationActor(ctx context.Context, botID int64, chat, user Row) (Row, error) {
	return a.requireGroupPanelActor(ctx, botID, chat, user, false)
}

func (a *App) runGroupAnnouncements(ctx context.Context) {
	var lastCleanup time.Time
	for ctx.Err() == nil {
		if err := a.GroupAnnouncementsOnce(ctx); err != nil && ctx.Err() == nil {
			log.Printf("group announcements: sweep failed (%T)", err)
		}
		if time.Since(lastCleanup) >= 30*time.Second {
			if err := a.GroupKeywordReplyMaintenanceOnce(ctx); err != nil && ctx.Err() == nil {
				log.Printf("group replies: cleanup failed (%T)", err)
			}
			lastCleanup = time.Now()
		}
		if !waitContext(ctx, 200*time.Millisecond) {
			return
		}
	}
}
