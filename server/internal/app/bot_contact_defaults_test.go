package app

import (
	"context"
	"testing"
)

func TestGroupContactDefaultPolicyDeletesSilentlyMySQL(t *testing.T) {
	// Migrate an isolated database and use the real group creation path. Do not
	// explicitly enable spam options: this regression covers their defaults.
	a := newCatalogKeywordSearchFixture(t)
	ctx := context.Background()
	bot := Row{"id": 123456, "username": "contact_fixture_bot"}
	from := Row{"id": 654321, "first_name": "测试成员"}
	chatID := int64(-1000)
	for _, searchEnabled := range []bool{true, false} {
		for _, variant := range []string{"message", "forward", "edited"} {
			t.Run(variant+"_search_"+str(searchEnabled), func(t *testing.T) {
				chatID--
				chat := Row{"id": chatID, "type": "supergroup", "title": "联系人测试群"}
				group, err := a.rememberSecurityGroup(integer(bot["id"]), chat, integer(from["id"]))
				if err != nil {
					t.Fatal(err)
				}
				for _, key := range []string{"spam_enabled", "spam_block_contacts", "spam_block_checklists", "spam_block_external_replies"} {
					if !boolean(group[key]) {
						t.Fatal("new group did not enable spam protection by default", key)
					}
				}
				if _, err := a.DB.Exec("UPDATE ts_bot_groups SET search_enabled=? WHERE id=?", searchEnabled, group["id"]); err != nil {
					t.Fatal(err)
				}
				calls := []Row{}
				a.TelegramCall = func(_ context.Context, method string, params Row) (Row, error) {
					calls = append(calls, Row{"method": method, "params": params})
					if method == "getChatMember" {
						return Row{"status": "member", "user": from}, nil
					}
					return Row{"ok": true}, nil
				}
				message := Row{
					"chat": chat, "from": from, "message_id": 51,
					"contact":          Row{"first_name": "普通联系人", "phone_number": "+12025550123"},
					"reply_to_message": Row{"chat": chat, "message_id": 50, "text": "原消息"},
				}
				field := "message"
				if variant == "forward" {
					message["forward_origin"] = Row{"type": "user", "sender_user": from, "date": 1700000000}
				} else if variant == "edited" {
					field = "edited_message"
					message["edit_date"] = 1700000001
				}
				if err := a.handleUpdate(ctx, Row{field: message}, bot); err != nil {
					t.Fatal(err)
				}
				if len(calls) != 2 || str(calls[0]["method"]) != "getChatMember" || str(calls[1]["method"]) != "deleteMessage" {
					t.Fatal("default contact policy must only check identity and silently delete", calls)
				}
				params := object(calls[1]["params"])
				if integer(params["chat_id"]) != integer(chat["id"]) || integer(params["message_id"]) != 51 {
					t.Fatal("contact moderation deleted another chat or the referenced message", params)
				}
				record, err := one(a.DB, "SELECT blocked_count,last_block_reason FROM ts_bot_groups WHERE id=?", group["id"])
				if err != nil || integer(record["blocked_count"]) != 1 || str(record["last_block_reason"]) != "严格规则：联系人名片" {
					t.Fatal("default contact deletion did not record its reason", record, err)
				}
			})
		}
	}
}
