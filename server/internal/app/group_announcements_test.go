package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestGroupAnnouncementScheduleAndValidation(t *testing.T) {
	at := time.Date(2026, 12, 10, 8, 59, 59, 0, location)
	for _, tc := range []struct {
		task Row
		at   time.Time
		want string
	}{
		{Row{"schedule_type": "daily", "daily_time": "09:00"}, at, "2026-12-10 09:00:00"},
		{Row{"schedule_type": "daily", "daily_time": "09:00"}, at.Add(time.Second), "2026-12-11 09:00:00"},
		{Row{"schedule_type": "interval", "interval_minutes": 60}, at, "2026-12-10 09:59:59"},
	} {
		if got := cDate(nextGroupAnnouncement(tc.task, tc.at)); got != tc.want {
			t.Fatalf("next occurrence %s, want %s", got, tc.want)
		}
	}
	valid := Row{"title": "服务通知", "content": "每小时提醒", "enabled": 1, "schedule_type": "interval", "interval_minutes": 60, "daily_time": ""}
	for field, invalid := range map[string]any{
		"interval_minutes": "2.5", "daily_time": "25:00", "title": "",
		"content": strings.Repeat("😀", 1751), "enabled": 2, "schedule_type": "cron",
	} {
		if _, err := validateGroupAnnouncement(catalogMerge(valid, Row{field: invalid})); err == nil {
			t.Fatal("accepted invalid schedule field", field)
		}
	}
	if _, err := validateGroupAnnouncement(valid); err != nil {
		t.Fatal(err)
	}
	input, err := groupAnnouncementCommandInput(" DAILY\t09:30 | 标题 | 内容 | 保留竖线")
	if err != nil || str(input["schedule_type"]) != "daily" || str(input["daily_time"]) != "09:30" ||
		strings.TrimSpace(str(input["content"])) != "内容 | 保留竖线" {
		t.Fatal("schedule command did not retain content or accept whitespace and casing", input, err)
	}
	for _, text := range []string{"daily09:30|标题|内容", "cron *|标题|内容", "daily 09:30|标题", ""} {
		if _, err := groupAnnouncementCommandInput(text); err == nil {
			t.Fatal("invalid schedule command input accepted", text)
		}
	}
}

type groupAnnouncementFixture struct {
	a     *App
	group Row
	botID int64
}

func newGroupAnnouncementFixture(t *testing.T, limit int64) groupAnnouncementFixture {
	t.Helper()
	a := botWorkerTestApp(t)
	credential, err := a.botCredentials()
	if err != nil {
		t.Fatal(err)
	}
	botID := botCredentialID(credential)
	if botID <= 0 {
		t.Skip("announcement fixture needs a configured local bot identity")
	}
	id, err := catalogInsert(a.DB, "bot_groups", Row{
		"bot_id": botID, "chat_id": -int64(9_700_000_000_000 + securityRandom(1_000_000_000)),
		"title": "announcement_fixture", "status": "administrator", "ad_keywords": "", "allow_domains": "",
		"announcements_enabled": 1, "announcement_limit": limit, "search_enabled": 0,
		"created_at": now(), "updated_at": now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = a.DB.Exec("DELETE FROM ts_bot_groups WHERE id=?", id)
		_, _ = a.DB.Exec("DELETE FROM ts_bot_group_announcement_gates WHERE bot_id=? AND group_id=?", botID, id)
		_, _ = a.DB.Exec("DELETE FROM ts_audit_logs WHERE actor_id IS NULL AND (detail LIKE ? OR detail LIKE ?)",
			"群记录 #"+str(id)+"，任务 #%", "群记录 #"+str(id)+"；Telegram 管理员 %")
	})
	group, err := one(a.DB, "SELECT * FROM ts_bot_groups WHERE id=?", id)
	if err != nil {
		t.Fatal(err)
	}
	return groupAnnouncementFixture{a: a, group: group, botID: botID}
}

func (f groupAnnouncementFixture) add(t *testing.T, enabled bool, key string) Row {
	t.Helper()
	task, err := f.a.saveGroupAnnouncement(integer(f.group["id"]), 0, Row{
		"title": "测试定时消息", "content": "测试内容", "enabled": enabled,
	}, 0, 0, key)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func (f groupAnnouncementFixture) due(t *testing.T, task Row) {
	t.Helper()
	if _, err := f.a.DB.Exec("UPDATE ts_bot_group_announcements SET ready_at=?,next_run_at=? WHERE id=?", time.Now().Add(-time.Second).UnixMilli(), cDate(time.Now().Add(-time.Second)), task["id"]); err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.DB.Exec("INSERT INTO ts_bot_group_announcement_gates(bot_id,group_id,next_at) VALUES(?,0,0) ON DUPLICATE KEY UPDATE next_at=0", f.botID); err != nil {
		t.Fatal(err)
	}
}

func TestGroupAnnouncementMySQLConcurrentQuotaAndReplay(t *testing.T) {
	f := newGroupAnnouncementFixture(t, 2)
	groupID := integer(f.group["id"])
	// A duplicate Telegram update reuses its task even when the quota is full.
	first := f.add(t, false, "same-command")
	var mu sync.Mutex
	successes := 0
	failures := []error{}
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			_, err := f.a.saveGroupAnnouncement(groupID, 0, Row{"title": "并发任务", "content": "并发配额测试", "enabled": 0}, 0, 0, "")
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				successes++
				return
			}
			var domain *DomainError
			if !errors.As(err, &domain) || domain.Status != 409 {
				failures = append(failures, err)
			}
		})
	}
	wg.Wait()
	if successes != 1 || len(failures) != 0 {
		t.Fatalf("concurrent quota not enforced: successes=%d errors=%v", successes, failures)
	}
	replayed := f.add(t, false, "same-command")
	if integer(first["id"]) != integer(replayed["id"]) {
		t.Fatal("replayed command created another task")
	}
	total, err := cCount(f.a.DB, "SELECT COUNT(*) FROM ts_bot_group_announcements WHERE group_id=?", groupID)
	if err != nil || total != 2 {
		t.Fatal("disabled tasks did not consume the group quota", total, err)
	}
}

func TestGroupAnnouncementMySQLSearchOffDispatchAndPause(t *testing.T) {
	f := newGroupAnnouncementFixture(t, 5)
	task := f.add(t, true, "")
	f.due(t, task)
	calls := 0
	f.a.TelegramCall = func(_ context.Context, method string, p Row) (Row, error) {
		if method != "sendMessage" || integer(p["chat_id"]) != integer(f.group["chat_id"]) {
			t.Fatal("unexpected Telegram operation", method, p)
		}
		calls++
		return Row{"message_id": 123}, nil
	}
	if err := f.a.GroupAnnouncementsOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	record, err := groupAnnouncementRecord(f.a.DB, integer(f.group["id"]), integer(task["id"]))
	if err != nil || calls != 1 || record["last_sent_at"] == nil || integer(record["ready_at"]) <= time.Now().UnixMilli() {
		t.Fatal("search-disabled group did not send or advance its schedule", calls, record, err)
	}
	if _, err := f.a.saveGroupSettings(integer(f.group["id"]), Row{"announcements_enabled": 0}, 0, 0); err != nil {
		t.Fatal(err)
	}
	record, err = groupAnnouncementRecord(f.a.DB, integer(f.group["id"]), integer(task["id"]))
	if err != nil || record["ready_at"] != nil || record["next_run_at"] != nil {
		t.Fatal("group pause left a runnable task", record, err)
	}
	if _, err := f.a.saveGroupSettings(integer(f.group["id"]), Row{"announcements_enabled": 1}, 0, 0); err != nil {
		t.Fatal(err)
	}
	record, err = groupAnnouncementRecord(f.a.DB, integer(f.group["id"]), integer(task["id"]))
	if err != nil || integer(record["ready_at"]) <= time.Now().UnixMilli() {
		t.Fatal("group resume did not schedule a future occurrence", record, err)
	}
}

func TestGroupAnnouncementMySQLRateLimitAndAmbiguousSend(t *testing.T) {
	f := newGroupAnnouncementFixture(t, 5)
	task := f.add(t, true, "")
	f.due(t, task)
	calls := 0
	f.a.TelegramCall = func(context.Context, string, Row) (Row, error) {
		calls++
		return nil, &TelegramError{Code: 429, RetryAfter: 45, Description: "fixture flood limit"}
	}
	if err := f.a.GroupAnnouncementsOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	record, err := groupAnnouncementRecord(f.a.DB, integer(f.group["id"]), integer(task["id"]))
	if err != nil || calls != 1 || integer(record["retry_count"]) != 1 || integer(record["ready_at"]) < time.Now().Add(40*time.Second).UnixMilli() || record["last_sent_at"] != nil {
		t.Fatal("429 was not durably deferred", record, err)
	}
	if err := f.a.GroupAnnouncementsOnce(context.Background()); err != nil || calls != 1 {
		t.Fatal("429 cooldown was ignored", err, calls)
	}
	f.due(t, task)
	if _, err := f.a.DB.Exec("UPDATE ts_bot_group_announcement_gates SET next_at=0 WHERE bot_id=? AND group_id=?", f.botID, f.group["id"]); err != nil {
		t.Fatal(err)
	}
	f.a.TelegramCall = func(context.Context, string, Row) (Row, error) {
		calls++
		return nil, errors.New("response lost after send")
	}
	if err := f.a.GroupAnnouncementsOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	record, err = groupAnnouncementRecord(f.a.DB, integer(f.group["id"]), integer(task["id"]))
	if err != nil || calls != 2 || integer(record["ready_at"]) < time.Now().Add(59*time.Minute).UnixMilli() || record["last_sent_at"] != nil || str(record["last_error"]) == "" {
		t.Fatal("ambiguous send was replayed instead of advancing", record, err)
	}
}

func TestGroupAnnouncementMySQLExpiredLeaseDoesNotResend(t *testing.T) {
	f := newGroupAnnouncementFixture(t, 5)
	task := f.add(t, true, "")
	f.due(t, task)
	if _, err := f.a.DB.Exec("UPDATE ts_bot_group_announcements SET lease_token=? WHERE id=?", randomHex(16), task["id"]); err != nil {
		t.Fatal(err)
	}
	f.a.TelegramCall = func(context.Context, string, Row) (Row, error) {
		t.Fatal("an expired send lease must not replay the uncertain send")
		return nil, nil
	}
	if err := f.a.GroupAnnouncementsOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	record, err := groupAnnouncementRecord(f.a.DB, integer(f.group["id"]), integer(task["id"]))
	if err != nil || str(record["lease_token"]) != "" || integer(record["ready_at"]) <= time.Now().UnixMilli() || str(record["last_error"]) == "" {
		t.Fatal("expired lease was not retired safely", record, err)
	}
}

func TestGroupAnnouncementMySQLPauseInvalidatesClaim(t *testing.T) {
	f := newGroupAnnouncementFixture(t, 5)
	task := f.add(t, true, "")
	f.due(t, task)
	claim, err := f.a.claimGroupAnnouncement(context.Background(), f.botID)
	if err != nil || claim == nil {
		t.Fatal("could not claim scheduled task", err)
	}
	if _, err := f.a.saveGroupSettings(integer(f.group["id"]), Row{"announcements_enabled": 0}, 0, 0); err != nil {
		t.Fatal(err)
	}
	f.a.TelegramCall = func(context.Context, string, Row) (Row, error) {
		t.Fatal("a claimed task was sent after its group was paused")
		return nil, nil
	}
	credential, err := f.a.botCredentials()
	if err != nil {
		t.Fatal(err)
	}
	if err := f.a.dispatchGroupAnnouncement(context.Background(), claim, credential); err != nil {
		t.Fatal(err)
	}
	record, err := groupAnnouncementRecord(f.a.DB, integer(f.group["id"]), integer(task["id"]))
	if err != nil || record["ready_at"] != nil || str(record["lease_token"]) != "" || record["last_sent_at"] != nil {
		t.Fatal("completion of a paused claim revived its schedule", record, err)
	}
}

func TestGroupAnnouncementMySQLConcurrentClaimAndGroupPacing(t *testing.T) {
	f := newGroupAnnouncementFixture(t, 5)
	// The direct claimant can use an isolated synthetic bot, keeping the shared
	// live bot's pacing untouched while concurrent claim transactions run.
	f.botID = int64(9_800_000_000_000 + securityRandom(1_000_000_000))
	if _, err := f.a.DB.Exec("UPDATE ts_bot_groups SET bot_id=? WHERE id=?", f.botID, f.group["id"]); err != nil {
		t.Fatal(err)
	}
	f.group["bot_id"] = f.botID
	t.Cleanup(func() {
		_, _ = f.a.DB.Exec("DELETE FROM ts_bot_group_announcement_gates WHERE bot_id=?", f.botID)
	})
	first := f.add(t, true, "")
	second := f.add(t, true, "")
	f.due(t, first)
	if _, err := f.a.DB.Exec("UPDATE ts_bot_group_announcements SET ready_at=1 WHERE id=?", second["id"]); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var claims []Row
	var failures []error
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			row, err := f.a.claimGroupAnnouncement(context.Background(), f.botID)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failures = append(failures, err)
			}
			if row != nil {
				claims = append(claims, row)
			}
		})
	}
	wg.Wait()
	if len(failures) != 0 || len(claims) != 1 {
		t.Fatal("concurrent workers claimed a duplicate occurrence or bypassed bot pacing", claims, failures)
	}
	if _, err := f.a.DB.Exec("UPDATE ts_bot_group_announcement_gates SET next_at=0 WHERE bot_id=? AND group_id=0", f.botID); err != nil {
		t.Fatal(err)
	}
	next, err := f.a.claimGroupAnnouncement(context.Background(), f.botID)
	if err != nil || next != nil {
		t.Fatal("another task in the same group bypassed the four-second spacing", next, err)
	}
	groupGate, err := one(f.a.DB, "SELECT next_at FROM ts_bot_group_announcement_gates WHERE bot_id=? AND group_id=?", f.botID, f.group["id"])
	if err != nil || integer(groupGate["next_at"]) < time.Now().Add(3*time.Second).UnixMilli() {
		t.Fatal("group pacing was not persisted", groupGate, err)
	}
}

func TestGroupAnnouncementMySQLCommandsEditPagesAndAdminRoles(t *testing.T) {
	f := newGroupAnnouncementFixture(t, 20)
	groupID := integer(f.group["id"])
	actorID := int64(9_700_000_000_000 + securityRandom(1_000_000_000))
	if _, err := f.a.DB.Exec("UPDATE ts_bot_groups SET inviter_id=? WHERE id=?", actorID, groupID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = f.a.DB.Exec("DELETE FROM ts_audit_logs WHERE actor_id IS NULL AND detail LIKE ?", "群记录 #"+str(groupID)+"，任务 #%")
	})
	role, text := "member", ""
	f.a.TelegramCall = func(_ context.Context, method string, p Row) (Row, error) {
		switch method {
		case "getChatMember":
			return Row{"status": role}, nil
		case "sendMessage":
			text = str(p["text"])
			return Row{"message_id": 201}, nil
		default:
			t.Fatal("unexpected schedule command operation", method)
			return nil, nil
		}
	}
	m := Row{
		"chat": Row{"id": f.group["chat_id"], "type": "supergroup"}, "from": Row{"id": actorID},
		"message_id": 101,
	}
	if err := f.a.groupAnnouncementCommand(context.Background(), m, f.botID, "list"); err == nil || text != "" {
		t.Fatal("an ordinary member inviter configured scheduled messages", err)
	}
	task := f.add(t, true, "")
	role = "administrator"
	if err := f.a.groupAnnouncementCommand(context.Background(), m, f.botID,
		fmt.Sprintf("EDIT\t%d\tDAILY\t09:45 | 修改标题 | 新内容 | 保留", integer(task["id"]))); err != nil {
		t.Fatal(err)
	}
	record, err := groupAnnouncementRecord(f.a.DB, groupID, integer(task["id"]))
	if err != nil || str(record["title"]) != "修改标题" || str(record["content"]) != "新内容 | 保留" ||
		str(record["schedule_type"]) != "daily" || str(record["daily_time"]) != "09:45" || !strings.Contains(text, "已更新") {
		t.Fatal("administrator command did not edit the existing task", record, text, err)
	}
	var lastID int64
	for i := range 10 {
		item, err := f.a.saveGroupAnnouncement(groupID, 0, Row{"title": fmt.Sprintf("任务%d", i+2), "content": "测试内容"}, 0, 0, "")
		if err != nil {
			t.Fatal(err)
		}
		lastID = integer(item["id"])
	}
	if err := f.a.groupAnnouncementCommand(context.Background(), m, f.botID, "LIST\t2"); err != nil ||
		!strings.Contains(text, fmt.Sprintf("#%d ", lastID)) || strings.Contains(text, "#"+str(task["id"])+" ") ||
		!strings.Contains(text, "第 2/2 页") || !strings.Contains(text, "/schedule list 1") || strings.Contains(text, "网站") {
		t.Fatal("the second command page is incomplete or points outside Telegram", text, err)
	}
	for _, input := range []string{"on extra", "OFF\tunexpected", "list 0", "list 3", "list 2 extra", "edit nope daily 09:00|标题|内容"} {
		text = ""
		if err := f.a.groupAnnouncementCommand(context.Background(), m, f.botID, input); err == nil || text != "" {
			t.Fatal("invalid command arguments were accepted", input, text, err)
		}
	}
	role = "creator"
	if err := f.a.groupAnnouncementCommand(context.Background(), m, f.botID, "OFF"); err != nil || !strings.Contains(text, "已关闭") {
		t.Fatal("group owner could not pause scheduled messages", text, err)
	}
	group, err := one(f.a.DB, "SELECT announcements_enabled FROM ts_bot_groups WHERE id=?", groupID)
	if err != nil || boolean(group["announcements_enabled"]) {
		t.Fatal("owner command did not persist the group pause", group, err)
	}
}
