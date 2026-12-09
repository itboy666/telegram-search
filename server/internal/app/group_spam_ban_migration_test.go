package app

import (
	"context"
	"testing"
)

func TestGroupSpamBanMigrationRegistered(t *testing.T) {
	count := 0
	for _, version := range migrationVersions {
		if version == groupSpamBanMigration {
			count++
		}
	}
	if groupSpamBanMigration != "028_group_spam_ban" || count != 1 {
		t.Fatalf("spam ban migration registration: version=%q count=%d", groupSpamBanMigration, count)
	}
}

func TestGroupSpamBanMigration(t *testing.T) {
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
		t.Fatal("spam ban migration must not contact Telegram")
		return nil, nil
	}
	if err = a.migrate(ctx, false); err != nil {
		t.Fatal(err)
	}

	// Recreate the pre-028 schema only inside this disposable database.
	if _, err = db.Exec("DELETE FROM ts_schema_migrations WHERE version=?", groupSpamBanMigration); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("ALTER TABLE ts_bot_groups DROP COLUMN spam_ban_users"); err != nil {
		t.Fatal(err)
	}
	if _, err = a.rememberSecurityGroup(1, Row{"id": -42, "title": "Existing group"}, 7); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("UPDATE ts_bot_groups SET spam_enabled=0,spam_block_contacts=0,spam_keywords='垃圾推广',blocked_count=12,last_block_reason='此前删除',last_blocked_at=123456,search_enabled=0,welcome_template='欢迎 {{mention}}' WHERE bot_id=1 AND chat_id=-42"); err != nil {
		t.Fatal(err)
	}
	if err = a.migrate(ctx, false); err != nil {
		t.Fatal(err)
	}
	assertDefaultAndRegistration := func() {
		t.Helper()
		column, err := one(db, "SELECT COLUMN_DEFAULT AS default_value,IS_NULLABLE AS nullable FROM information_schema.columns WHERE table_schema=DATABASE() AND table_name='ts_bot_groups' AND column_name='spam_ban_users'")
		if err != nil || column == nil || str(column["default_value"]) != "0" || str(column["nullable"]) != "NO" {
			t.Fatal("spam ban column must be NOT NULL and default off", column, err)
		}
		version, err := one(db, "SELECT COUNT(*) AS n FROM ts_schema_migrations WHERE version=?", groupSpamBanMigration)
		if err != nil || integer(version["n"]) != 1 {
			t.Fatal("spam ban migration was not registered exactly once", version, err)
		}
	}
	assertGroup := func(chatID, enabled int64, checkExisting bool) {
		t.Helper()
		group, err := one(db, "SELECT * FROM ts_bot_groups WHERE bot_id=1 AND chat_id=?", chatID)
		if err != nil || group == nil || integer(group["spam_ban_users"]) != enabled {
			t.Fatal("unexpected spam ban preference", chatID, group, err)
		}
		if checkExisting && (integer(group["spam_enabled"]) != 0 || integer(group["spam_block_contacts"]) != 0 || str(group["spam_keywords"]) != "垃圾推广" || integer(group["blocked_count"]) != 12 || str(group["last_block_reason"]) != "此前删除" || integer(group["last_blocked_at"]) != 123456 || integer(group["search_enabled"]) != 0 || str(group["welcome_template"]) != "欢迎 {{mention}}") {
			t.Fatal("spam ban migration changed unrelated group settings or diagnostics", group)
		}
	}
	assertDefaultAndRegistration()
	assertGroup(-42, 0, true)
	if _, err = a.rememberSecurityGroup(1, Row{"id": -43, "title": "New group"}, 7); err != nil {
		t.Fatal(err)
	}
	assertGroup(-43, 0, false)

	if _, err = db.Exec("UPDATE ts_bot_groups SET spam_ban_users=1 WHERE bot_id=1 AND chat_id=-42"); err != nil {
		t.Fatal(err)
	}
	if err = a.migrate(ctx, false); err != nil {
		t.Fatal(err)
	}
	if _, err = a.rememberSecurityGroup(1, Row{"id": -42, "title": "Rejoined group"}, 8); err != nil {
		t.Fatal(err)
	}
	assertDefaultAndRegistration()
	assertGroup(-42, 1, true)
	assertGroup(-43, 0, false)
}
