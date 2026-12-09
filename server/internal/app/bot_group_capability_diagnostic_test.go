package app

import (
	"context"
	"strings"
	"testing"
)

func TestGroupBanCapabilityDiagnosticsMySQL(t *testing.T) {
	a := newCatalogKeywordSearchFixture(t)
	ctx := context.Background()
	const botID, chatID = int64(908812), int64(-908812)
	chat := Row{"id": chatID, "type": "group", "title": "Basic group capability fixture"}
	group, err := a.rememberSecurityGroup(botID, chat, 0)
	if err != nil {
		t.Fatal(err)
	}
	member := fullGroupBotMember(Row{"id": botID}, "administrator")
	a.TelegramCall = func(_ context.Context, method string, params Row) (Row, error) {
		if integer(params["chat_id"]) != chatID {
			t.Fatal("capability check targeted a different group", params)
		}
		switch method {
		case "getChat":
			return chat, nil
		case "getChatMember":
			if integer(params["user_id"]) != botID {
				t.Fatal("capability check targeted a member rather than the bot", params)
			}
			return member, nil
		default:
			t.Fatal("capability check attempted a Telegram mutation", method)
			return nil, nil
		}
	}
	assertStoredRestrict := func(want bool) {
		t.Helper()
		record, err := one(a.DB, "SELECT can_restrict FROM ts_bot_groups WHERE id=?", group["id"])
		if err != nil || boolean(record["can_restrict"]) != want {
			t.Fatal("incorrect stored restriction capability", record, err)
		}
	}
	ban := Row{"spam_enabled": 1, "spam_ban_users": 1}
	if err := a.checkGroupCapabilities(ctx, group, ban); err != nil {
		t.Fatal("basic group with restriction permission cannot enable spam bans", err)
	}
	assertStoredRestrict(true)
	if _, err := a.refreshGroupSearchPermissions(ctx, botID, chat); err != nil {
		t.Fatal(err)
	}
	assertStoredRestrict(true)

	// Basic-group bans and supergroup per-member verification restrictions are
	// different capabilities; the latter must not become available here.
	if err := a.checkGroupCapabilities(ctx, group, Row{"join_verify_mode": "emoji"}); err == nil || !strings.Contains(err.Error(), "超级群组") {
		t.Fatal("basic group unexpectedly accepted newcomer verification", err)
	}
	assertStoredRestrict(true)
	chat["type"] = "supergroup"
	if err := a.checkGroupCapabilities(ctx, group, Row{"join_verify_mode": "emoji"}); err != nil {
		t.Fatal("supergroup with restriction permission rejected newcomer verification", err)
	}

	// Both writers must also clear stale diagnostics after a right is revoked
	// or the bot ceases to be an administrator.
	for _, status := range []string{"administrator", "member"} {
		member["status"] = status
		member["can_restrict_members"] = status != "administrator"
		if err := a.checkGroupCapabilities(ctx, group, ban); err == nil {
			t.Fatal("spam bans accepted without administrator restriction authority", member)
		}
		assertStoredRestrict(false)
		if _, err := a.refreshGroupSearchPermissions(ctx, botID, chat); err != nil {
			t.Fatal(err)
		}
		assertStoredRestrict(false)
	}
}
