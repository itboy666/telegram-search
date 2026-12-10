package app

import (
	"context"
	"testing"
)

func TestGroupAutomationMigrationRegistered(t *testing.T) {
	count := 0
	for _, version := range migrationVersions {
		if version == groupAutomationMigration {
			count++
		}
	}
	if groupAutomationMigration != "029_group_automation" || count != 1 {
		t.Fatalf("automation migration registration: version=%q count=%d", groupAutomationMigration, count)
	}
}

func TestGroupAutomationMigrationPreservesExistingConfiguration(t *testing.T) {
	d := installerDatabaseFixture(t)
	ctx := context.Background()
	connection, err := installDB(ctx, d, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = connection.ExecContext(ctx, "CREATE DATABASE `"+d.Name+"`"); err != nil {
		connection.Close()
		t.Fatal(err)
	}
	connection.Close()
	db, err := installDB(ctx, d, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	a := appWithDatabase(installerRoot(t), d.env(), db)
	a.TelegramCall = func(context.Context, string, Row) (Row, error) {
		t.Fatal("automation migration must not contact Telegram")
		return nil, nil
	}
	if err = a.migrate(ctx, false); err != nil {
		t.Fatal(err)
	}
	// Only the disposable database is rolled back to the pre-029 schema.
	if _, err = db.Exec("DROP TABLE ts_bot_group_reply_deliveries,ts_bot_group_reply_rules,ts_bot_group_announcements,ts_bot_group_announcement_gates"); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("ALTER TABLE ts_bot_groups DROP COLUMN announcements_enabled,DROP COLUMN keyword_replies_enabled,DROP COLUMN announcement_limit"); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("DELETE FROM ts_schema_migrations WHERE version=?", groupAutomationMigration); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("DELETE FROM ts_settings WHERE name=?", settingGroupAnnouncementFreeLimit); err != nil {
		t.Fatal(err)
	}
	group, err := a.rememberSecurityGroup(1, Row{"id": -42, "title": "Existing managed group"}, 7)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("UPDATE ts_bot_groups SET search_enabled=0,ad_mode='links',welcome_template='欢迎 {{mention}}',blocked_count=42 WHERE id=?", group["id"]); err != nil {
		t.Fatal(err)
	}
	if err = a.migrate(ctx, false); err != nil {
		t.Fatal(err)
	}
	group, err = one(db, "SELECT * FROM ts_bot_groups WHERE id=?", group["id"])
	if err != nil || boolean(group["announcements_enabled"]) || boolean(group["keyword_replies_enabled"]) || group["announcement_limit"] != nil ||
		boolean(group["search_enabled"]) || str(group["ad_mode"]) != "links" || str(group["welcome_template"]) != "欢迎 {{mention}}" || integer(group["blocked_count"]) != 42 {
		t.Fatal("automation upgrade changed existing group configuration or enabled automation", group, err)
	}
	for _, field := range []string{"announcements_enabled", "keyword_replies_enabled"} {
		column, err := one(db, `SELECT COLUMN_DEFAULT AS default_value,IS_NULLABLE AS nullable FROM information_schema.columns
			WHERE table_schema=DATABASE() AND table_name='ts_bot_groups' AND column_name=?`, field)
		if err != nil || str(column["default_value"]) != "0" || str(column["nullable"]) != "NO" {
			t.Fatal("automation switch must default off", field, column, err)
		}
	}
	column, err := one(db, `SELECT COLUMN_DEFAULT AS default_value,IS_NULLABLE AS nullable FROM information_schema.columns
		WHERE table_schema=DATABASE() AND table_name='ts_bot_groups' AND column_name='announcement_limit'`)
	if err != nil || column["default_value"] != nil || str(column["nullable"]) != "YES" {
		t.Fatal("per-group override must default to inherited quota", column, err)
	}
	if limit, err := groupAnnouncementLimit(db, group); err != nil || limit != 5 {
		t.Fatal("global free quota did not default to five", limit, err)
	}
	if _, err = a.saveGroupSettings(integer(group["id"]), Row{"announcements_enabled": 1, "keyword_replies_enabled": 1, "announcement_limit": 2}, 0, 0); err != nil {
		t.Fatal(err)
	}
	task, err := a.saveGroupAnnouncement(integer(group["id"]), 0, Row{"title": "定时通知", "content": "保留任务", "schedule_type": "daily", "daily_time": "09:30"}, 0, 0, "")
	if err != nil {
		t.Fatal(err)
	}
	rule, err := a.saveGroupReply(integer(group["id"]), 0, 0, 0, Row{"keyword": "帮助", "content": "保留回复"})
	if err != nil {
		t.Fatal(err)
	}
	if err = a.saveSetting(settingGroupAnnouncementFreeLimit, "9"); err != nil {
		t.Fatal(err)
	}
	beforeGroup, err := one(db, "SELECT * FROM ts_bot_groups WHERE id=?", group["id"])
	if err != nil {
		t.Fatal(err)
	}
	if err = a.migrate(ctx, false); err != nil {
		t.Fatal(err)
	}
	afterGroup, err := one(db, "SELECT * FROM ts_bot_groups WHERE id=?", group["id"])
	if err != nil || encode(beforeGroup) != encode(afterGroup) {
		t.Fatal("repeated migration changed explicit group choices", afterGroup, err)
	}
	afterTask, err := groupAnnouncementRecord(db, integer(group["id"]), integer(task["id"]))
	if err != nil || encode(afterTask) != encode(task) {
		t.Fatal("repeated migration changed the scheduled task", afterTask, err)
	}
	afterRule, err := one(db, "SELECT * FROM ts_bot_group_reply_rules WHERE id=?", rule["id"])
	if err != nil || str(afterRule["keyword"]) != "帮助" || str(afterRule["content"]) != "保留回复" || str(afterRule["match_mode"]) != "fuzzy" {
		t.Fatal("repeated migration changed the keyword rule", afterRule, err)
	}
	setting, err := one(db, "SELECT value FROM ts_settings WHERE name=?", settingGroupAnnouncementFreeLimit)
	if err != nil || str(setting["value"]) != "9" {
		t.Fatal("repeated migration replaced the global quota", setting, err)
	}
	registered, err := cCount(db, "SELECT COUNT(*) FROM ts_schema_migrations WHERE version=?", groupAutomationMigration)
	if err != nil || registered != 1 {
		t.Fatal("automation migration was not registered once", registered, err)
	}
}
