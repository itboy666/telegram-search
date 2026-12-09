package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

type botGroupFixture struct {
	t               *testing.T
	a               *App
	bot, chat, from Row
	keyword         string
	thread          int64
	userID          int64
	calls           []Row
	resourceIDs     []int64
	updateIDs       []int64
	nextMessage     int64
	botMember       Row
}

func fullGroupBotMember(bot Row, status string) Row {
	member := Row{"status": status, "user": Row{"id": bot["id"], "is_bot": true}}
	if status == "administrator" {
		for _, key := range []string{
			"can_manage_chat", "can_change_info", "can_delete_messages", "can_invite_users",
			"can_restrict_members", "can_pin_messages", "can_promote_members", "can_manage_video_chats",
			"can_manage_topics", "can_post_stories", "can_edit_stories", "can_delete_stories", "can_manage_tags",
			"can_send_welcome_messages",
		} {
			member[key] = true
		}
	}
	return member
}

func newBotGroupFixture(t *testing.T, chatType string, thread int64) *botGroupFixture {
	t.Helper()
	a := botWorkerTestApp(t)
	credentials, err := a.botCredentials()
	if err != nil {
		t.Fatal(err)
	}
	bot := object(credentials["bot"])
	if integer(bot["id"]) == 0 {
		t.Skip("group flow fixtures require an existing local bot identity; no network call is made")
	}
	id := int64(9_300_000_000_000) + int64(securityRandom(1_000_000_000))
	f := &botGroupFixture{
		t: t, a: a, bot: bot, thread: thread, nextMessage: 1000,
		chat:    Row{"id": -id, "type": chatType, "title": "Go isolated group fixture"},
		from:    Row{"id": id, "first_name": "Group fixture", "is_bot": false},
		keyword: "服务器_" + randomHex(6),
	}
	f.botMember = fullGroupBotMember(bot, "administrator")
	if thread != 0 && chatType == "supergroup" {
		f.chat["is_forum"] = true
	}
	t.Cleanup(func() {
		botID, chatID, tgID := integer(f.bot["id"]), integer(f.chat["id"]), integer(f.from["id"])
		for _, table := range []string{"bot_chat_views", "bot_message_cleanup"} {
			_, _ = a.DB.Exec("DELETE FROM ts_"+table+" WHERE bot_id=? AND chat_id IN(?,?)", botID, chatID, tgID)
		}
		snapshots, err := query(a.DB, "SELECT search_token FROM ts_bot_sessions WHERE chat_id=?", chatID)
		if err != nil {
			t.Error("read test snapshots for cleanup", err)
		}
		for _, snapshot := range snapshots {
			if token := str(snapshot["search_token"]); token != "" {
				if _, err = a.DB.Exec("DELETE FROM ts_search_snapshots WHERE token_hash=?", hash(token)); err != nil {
					t.Error("snapshot cleanup", err)
				}
			}
		}
		_, _ = a.DB.Exec("DELETE FROM ts_bot_sessions WHERE chat_id=?", chatID)
		_, _ = a.DB.Exec("DELETE FROM ts_bot_verifications WHERE bot_id=? AND chat_id=?", botID, chatID)
		_, _ = a.DB.Exec("DELETE FROM ts_bot_join_challenges WHERE bot_id=? AND chat_id=?", botID, chatID)
		_, _ = a.DB.Exec("DELETE FROM ts_bot_transient_messages WHERE bot_id=? AND chat_id=?", botID, chatID)
		_, _ = a.DB.Exec("DELETE FROM ts_bot_groups WHERE bot_id=? AND chat_id=?", botID, chatID)
		_, _ = a.DB.Exec("DELETE FROM ts_search_logs WHERE query=?", f.keyword)
		if f.userID > 0 {
			for _, table := range []string{"telegram_profiles", "reward_claims", "wallet_entries", "wallets", "sessions"} {
				_, _ = a.DB.Exec("DELETE FROM ts_"+table+" WHERE user_id=?", f.userID)
			}
			_, _ = a.DB.Exec("DELETE FROM ts_users WHERE id=? AND telegram_id=?", f.userID, tgID)
		}
		for _, resource := range f.resourceIDs {
			_, _ = a.DB.Exec("DELETE FROM ts_resources WHERE id=?", resource)
		}
		for _, update := range f.updateIDs {
			_, _ = a.DB.Exec("DELETE FROM ts_bot_updates WHERE bot_id=? AND update_id=?", botID, update)
		}
		for _, key := range []string{
			"bot:" + str(tgID), "bot-callback:" + str(tgID),
			fmt.Sprintf("group-welcome:%d:%d", botID, chatID),
			fmt.Sprintf("group-start:%d:%d:%d", botID, chatID, tgID),
			fmt.Sprintf("group-start-chat:%d:%d", botID, chatID),
			fmt.Sprintf("group-config:%d:%d:%d", botID, chatID, tgID),
			fmt.Sprintf("group-rights-notice:%d:%d", botID, chatID),
			fmt.Sprintf("guard-search:%d:%d", botID, tgID),
			fmt.Sprintf("guard-chat:%d:%d", botID, chatID),
			fmt.Sprintf("guard-issue:%d:%d:%d", botID, chatID, tgID),
			fmt.Sprintf("guard-answer:%d:%d:%d", botID, chatID, tgID),
			fmt.Sprintf("guard-answer-notice:%d:%d:%d", botID, chatID, tgID),
		} {
			_, _ = a.DB.Exec("DELETE FROM ts_rate_limits WHERE bucket=?", key)
		}
	})
	f.userID, err = catalogInsert(a.DB, "users", Row{"username": "go_group_" + randomHex(8), "display_name": "Group fixture", "telegram_id": id, "status": 1, "created_at": now()})
	if err != nil {
		t.Fatal(err)
	}
	// A fixture-only zero claim prevents a live reward policy from changing its
	// global daily total while the search path is exercised.
	if _, err = a.DB.Exec("INSERT INTO ts_reward_claims(user_id,day,amount,source,created_at) VALUES(?,?,0,'bot',?)", f.userID, now()[:10], now()); err != nil {
		t.Fatal(err)
	}
	a.TelegramCall = func(_ context.Context, method string, p Row) (Row, error) {
		f.calls = append(f.calls, Row{"method": method, "params": decode(encode(p))})
		switch method {
		case "sendMessage", "sendPhoto":
			f.nextMessage++
			return Row{"message_id": f.nextMessage}, nil
		case "getChatMember":
			if integer(p["user_id"]) == integer(f.bot["id"]) {
				return f.botMember, nil
			}
			return Row{"status": "member"}, nil
		case "getChat":
			return f.chat, nil
		default:
			return Row{"ok": true}, nil
		}
	}
	return f
}

func (f *botGroupFixture) update(update Row) {
	f.t.Helper()
	id := time.Now().UnixMicro() + int64(securityRandom(1_000_000))
	f.updateIDs = append(f.updateIDs, id)
	update["update_id"] = id
	if err := f.a.processBotUpdate(context.Background(), update, f.bot); err != nil {
		f.t.Fatal(err)
	}
	state, err := one(f.a.DB, "SELECT state FROM ts_bot_updates WHERE bot_id=? AND update_id=?", f.bot["id"], id)
	if err != nil || str(state["state"]) != "done" {
		f.t.Fatal("group update was not completed", err)
	}
}

func (f *botGroupFixture) join() {
	f.t.Helper()
	f.joinAs("administrator")
}

func (f *botGroupFixture) joinAs(status string) {
	f.t.Helper()
	admin := status == "administrator"
	f.botMember = fullGroupBotMember(f.bot, status)
	f.update(Row{"my_chat_member": Row{
		"chat": f.chat, "from": f.from,
		"old_chat_member": Row{"status": "left", "user": Row{"id": f.bot["id"], "is_bot": true}},
		"new_chat_member": f.botMember,
	}})
	group, err := one(f.a.DB, "SELECT * FROM ts_bot_groups WHERE bot_id=? AND chat_id=?", f.bot["id"], f.chat["id"])
	if err != nil || group == nil || integer(group["inviter_id"]) != integer(f.from["id"]) ||
		str(group["status"]) != status || boolean(group["can_delete"]) != admin || boolean(group["search_ready"]) != admin {
		f.t.Fatal("membership event did not persist the group and inviter", err)
	}
	if len(f.calls) != 1 || str(f.calls[0]["method"]) != "sendMessage" || integer(object(f.calls[0]["params"])["chat_id"]) != integer(f.chat["id"]) {
		f.t.Fatal("membership onboarding was not sent to the group")
	}
	assertBotGroupWelcome(f.t, str(object(f.calls[0]["params"])["text"]), admin)
	f.calls = nil
}

func assertBotGroupWelcome(t *testing.T, text string, ready bool) {
	t.Helper()
	requiredText := []string{"管理员", "搜索验证", "新人验证", "消息限制", "广告拦截", "防刷屏"}
	if ready {
		requiredText = append(requiredText, "群搜索已开启", "直接发送关键词即可搜索", "回复对应消息")
	} else {
		requiredText = append(requiredText, "群搜索暂未开启", "将机器人设为管理员", "删除消息、封禁成员、置顶消息")
	}
	for _, required := range requiredText {
		if !strings.Contains(text, required) {
			t.Fatalf("membership welcome omitted %q", required)
		}
	}
	if strings.Contains(text, "/") {
		t.Fatal("membership welcome exposed hidden commands or website URLs")
	}
	for _, hint := range []string{"BotFather", "/setprivacy", "群隐私模式", "重新添加机器人入群"} {
		if strings.Contains(text, hint) {
			t.Fatalf("obsolete privacy hint %q present after administrator requirement", hint)
		}
	}
}

func TestBotGroupSearchWelcome(t *testing.T) {
	for _, status := range []string{"member", "administrator"} {
		t.Run(status, func(t *testing.T) {
			missing := groupAdminMissingRights(Row{"type": "supergroup"}, fullGroupBotMember(Row{"id": 1}, status))
			text := groupSearchWelcome(missing, true)
			assertBotGroupWelcome(t, text, status == "administrator")
			for _, permission := range missing {
				if !strings.Contains(text, permission) {
					t.Fatalf("incomplete group welcome omitted missing permission %q", permission)
				}
			}
		})
	}
}

func TestBotGroupSearchRequiresOnlyModerationRights(t *testing.T) {
	bot := Row{"id": 1}
	for _, chat := range []Row{{"type": "group"}, {"type": "supergroup"}, {"type": "supergroup", "is_forum": true}} {
		member := fullGroupBotMember(bot, "administrator")
		if missing := groupAdminMissingRights(chat, member); len(missing) != 0 {
			t.Fatalf("full group administrator unexpectedly lacks permissions: %v", missing)
		}
		if missing := groupAdminMissingRights(chat, fullGroupBotMember(bot, "member")); len(missing) == 0 {
			t.Fatal("ordinary group member satisfies administrator requirement")
		}
		for _, right := range []string{"can_delete_messages", "can_restrict_members", "can_pin_messages"} {
			incomplete := catalogMerge(member, Row{right: false})
			if missing := groupAdminMissingRights(chat, incomplete); !strings.Contains(strings.Join(missing, "、"), map[string]string{
				"can_delete_messages": "删除消息",
				"can_restrict_members": "封禁或限制成员",
				"can_pin_messages": "置顶消息",
			}[right]) {
				t.Fatalf("administrator without %s was accepted or diagnostic was unclear in %v: %v", right, chat, missing)
			}
		}
		for _, right := range []string{"can_manage_chat", "can_manage_video_chats", "can_promote_members", "can_change_info", "can_invite_users",
			"can_manage_tags", "can_post_stories", "can_edit_stories", "can_delete_stories", "can_manage_topics", "can_send_welcome_messages"} {
			incomplete := catalogMerge(member, Row{right: false})
			if missing := groupAdminMissingRights(chat, incomplete); len(missing) != 0 {
				t.Fatalf("unneeded permission %s still blocks search in %v: %v", right, chat, missing)
			}
		}
	}
}

func TestBotGroupPersonalCommandsAndMenuIsolation(t *testing.T) {
	for _, kind := range []string{"group", "supergroup"} {
		t.Run(kind, func(t *testing.T) {
			f := newBotGroupFixture(t, kind, 77)
			f.join()
			t.Cleanup(func() {
				for _, table := range []string{"bot_commerce_sessions", "bot_login_codes"} {
					_, _ = f.a.DB.Exec("DELETE FROM ts_"+table+" WHERE user_id=?", f.userID)
				}
			})
			private := catalogMerge(f.message(), Row{"chat": Row{"id": f.from["id"], "type": "private"}, "text": "/recharge"})
			f.update(Row{"message": private})
			before, err := one(f.a.DB, "SELECT * FROM ts_bot_commerce_sessions WHERE bot_id=? AND telegram_user_id=?", f.bot["id"], f.from["id"])
			if err != nil || str(before["state"]) != "recharge_methods" {
				t.Fatal("private recharge did not open", err)
			}
			f.calls = nil
			for _, command := range []string{"account", "wallet", "recharge", "cancel", "login"} {
				for _, suffix := range []string{"", "@" + str(f.bot["username"])} {
					f.update(Row{"message": catalogMerge(f.message(), Row{"text": "/" + command + suffix})})
				}
			}
			after, err := one(f.a.DB, "SELECT * FROM ts_bot_commerce_sessions WHERE id=?", before["id"])
			if err != nil || encode(before) != encode(after) || len(f.calls) != 0 {
				t.Fatal("group personal command exposed data or altered private checkout", err)
			}
			for _, table := range []string{"bot_login_codes", "recharges", "ad_orders"} {
				if n, err := cCount(f.a.DB, "SELECT COUNT(*) FROM ts_"+table+" WHERE user_id=?", f.userID); err != nil || n != 0 {
					t.Fatal("group personal command created state", table, err)
				}
			}
			for _, command := range []string{"/start", "/help", "/start auth_fixture"} {
				f.calls = nil
				f.update(Row{"message": catalogMerge(f.message(), Row{"text": command})})
				if len(f.calls) != 1 || str(f.calls[0]["method"]) != "sendMessage" {
					t.Fatal("group start/help did not send one search-only help message")
				}
				params := object(f.calls[0]["params"])
				if integer(params["message_thread_id"]) != 77 {
					t.Fatal("group help leaked personal navigation or lost topic context")
				}
				if command == "/help" {
					if str(params["text"]) != botGroupHelp || params["reply_markup"] != nil {
						t.Fatal("group help leaked personal navigation")
					}
				} else if !strings.Contains(str(params["text"]), "群搜索与安全管理") || params["reply_markup"] == nil {
					t.Fatal("group start did not expose management navigation")
				}
			}
			// A private home or wallet forwarded to a group cannot be operated.
			for _, data := range []string{"m:legacy:mine", "c:" + str(before["id"]) + ":" + str(before["revision"]) + ":recharge"} {
				f.calls = nil
				f.update(Row{"callback_query": Row{"id": "group-private-fixture", "from": f.from, "data": data, "message": Row{"chat": f.chat, "message_id": before["message_id"]}}})
				if len(f.calls) != 1 || str(f.calls[0]["method"]) != "answerCallbackQuery" || !boolean(object(f.calls[0]["params"])["show_alert"]) {
					t.Fatal("forwarded personal callback was not rejected privately")
				}
			}
		})
	}
}

func TestBotGroupCommandRolesRemainEnforced(t *testing.T) {
	f := newBotGroupFixture(t, "supergroup", 0)
	f.join()
	other := Row{"id": integer(f.from["id"]) + 1, "first_name": "Another fixture"}
	t.Cleanup(func() {
		for _, key := range []string{
			fmt.Sprintf("group-config:%v:%v:%v", f.bot["id"], f.chat["id"], other["id"]),
			"bot:" + str(other["id"]),
		} {
			_, _ = f.a.DB.Exec("DELETE FROM ts_rate_limits WHERE bucket=?", key)
		}
	})
	transport := f.a.TelegramCall
	role := "member"
	f.a.TelegramCall = func(ctx context.Context, method string, params Row) (Row, error) {
		if method == "getChatMember" && integer(params["user_id"]) != integer(f.bot["id"]) {
			f.calls = append(f.calls, Row{"method": method, "params": decode(encode(params))})
			return Row{"status": role}, nil
		}
		return transport(ctx, method, params)
	}
	for _, command := range []string{"/groupsettings", "/welcome off", "/ads on"} {
		f.calls = nil
		f.update(Row{"message": catalogMerge(f.message(), Row{"text": command, "from": other})})
		if !strings.Contains(f.lastMessage(), "管理员") || !strings.Contains(f.lastMessage(), "邀请") || !f.welcomeEnabled() {
			t.Fatal("ordinary member bypassed group management authorization")
		}
	}
	// The inviter remains authorized while an ordinary member of this group.
	f.calls = nil
	f.update(Row{"message": catalogMerge(f.message(), Row{"text": "/welcome off"})})
	if f.welcomeEnabled() || !strings.Contains(f.lastMessage(), "已保存") {
		t.Fatal("the ordinary-member inviter could not change group settings")
	}
	role, f.calls = "left", nil
	f.update(Row{"message": catalogMerge(f.message(), Row{"text": "/welcome on"})})
	if f.welcomeEnabled() {
		t.Fatal("inviter who left the group modified its settings")
	}
	role, f.calls = "administrator", nil
	f.update(Row{"message": catalogMerge(f.message(), Row{"text": "/groupsettings", "from": other})})
	if !strings.Contains(f.lastMessage(), "本群安全设置") {
		t.Fatal("administrator lost access to existing group management")
	}
	f.calls = nil
	f.update(Row{"message": catalogMerge(f.message(), Row{"text": "/welcome on", "from": other})})
	if !f.welcomeEnabled() || !strings.Contains(f.lastMessage(), "已保存") {
		t.Fatal("administrator could not change group settings")
	}
	role, f.calls = "creator", nil
	f.update(Row{"message": catalogMerge(f.message(), Row{"text": "/welcome off", "from": other})})
	if f.welcomeEnabled() || !strings.Contains(f.lastMessage(), "已保存") {
		t.Fatal("group owner could not change group settings")
	}
	// Hand-typed group commands in private cannot open group configuration.
	f.calls = nil
	for _, command := range []string{"/groupsettings", "/captcha emoji", "/maxlength 200", "/joinverify emoji", "/welcome on"} {
		f.update(Row{"message": catalogMerge(f.message(), Row{"chat": Row{"id": f.from["id"], "type": "private"}, "text": command})})
	}
	if len(f.calls) != 0 {
		t.Fatal("private chat displayed group-only functions")
	}
}

func (f *botGroupFixture) lastMessage() string {
	f.t.Helper()
	for i := len(f.calls) - 1; i >= 0; i-- {
		if str(f.calls[i]["method"]) == "sendMessage" {
			return str(object(f.calls[i]["params"])["text"])
		}
	}
	f.t.Fatal("expected a Telegram message")
	return ""
}

func (f *botGroupFixture) welcomeEnabled() bool {
	f.t.Helper()
	row, err := one(f.a.DB, "SELECT welcome_enabled FROM ts_bot_groups WHERE bot_id=? AND chat_id=?", f.bot["id"], f.chat["id"])
	if err != nil || row == nil {
		f.t.Fatalf("could not read group welcome setting: %v", err)
	}
	return boolean(row["welcome_enabled"])
}

func TestBotGroupMembershipWelcome(t *testing.T) {
	for _, kind := range []string{"group", "supergroup"} {
		for _, status := range []string{"member", "administrator"} {
			t.Run(kind+"/"+status, func(t *testing.T) {
				f := newBotGroupFixture(t, kind, 0)
				f.joinAs(status)
				// Membership refreshes must update status without repeating onboarding.
				f.update(Row{"my_chat_member": Row{
					"chat": f.chat, "from": f.from,
					"old_chat_member": f.botMember,
					"new_chat_member": f.botMember,
				}})
				if len(f.calls) != 0 {
					t.Fatal("unchanged membership repeated the welcome")
				}
			})
		}
	}
}

func (f *botGroupFixture) seedResources() {
	f.t.Helper()
	for i := int64(0); i <= f.a.botPageSize(); i++ {
		link := "https://t.me/go_group_" + randomHex(8)
		id, err := catalogInsert(f.a.DB, "resources", Row{"title": f.keyword + " " + str(i), "description": "", "url": link, "url_hash": hash(link), "type": "channel", "status": "published", "created_at": now(), "updated_at": now()})
		if err != nil {
			f.t.Fatal(err)
		}
		f.resourceIDs = append(f.resourceIDs, id)
	}
}

func (f *botGroupFixture) message() Row {
	return Row{"chat": f.chat, "from": f.from, "message_id": 101, "message_thread_id": f.thread, "text": f.keyword}
}

func (f *botGroupFixture) trustIfRequired() {
	f.t.Helper()
	policy := f.a.securityPolicy(integer(f.bot["id"]), integer(f.chat["id"]))
	if str(policy["mode"]) == "off" {
		return
	}
	_, err := f.a.DB.Exec("INSERT INTO ts_bot_verifications(bot_id,chat_id,user_id,policy_hash,state,answer_hashes,payload,reply_context,verified_until,expires_at) VALUES(?,?,?,?,'verified','[]','{}','{}',?,?)",
		f.bot["id"], f.chat["id"], f.from["id"], policy["hash"], time.Now().Unix()+3600, future(time.Hour))
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *botGroupFixture) session() Row {
	f.t.Helper()
	rows, err := query(f.a.DB, "SELECT * FROM ts_bot_sessions WHERE chat_id=? AND query=?", f.chat["id"], f.keyword)
	if err != nil || len(rows) != 1 {
		f.t.Fatalf("expected one search session, got %d: %v", len(rows), err)
	}
	return rows[0]
}

func (f *botGroupFixture) assertSearchReply(params Row) {
	f.t.Helper()
	if !strings.Contains(str(params["text"]), "搜索："+f.keyword) || !strings.Contains(str(params["text"]), "https://t.me/go_group_") {
		f.t.Fatal("plain keyword did not produce the seeded search results")
	}
	if integer(params["chat_id"]) != integer(f.chat["id"]) || integer(object(params["reply_parameters"])["message_id"]) != 101 || !boolean(object(params["reply_parameters"])["allow_sending_without_reply"]) || integer(params["message_thread_id"]) != f.thread {
		f.t.Fatal("search reply lost its group, original message or topic")
	}
}

func TestBotGroupPlainKeywordFlow(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		thread     int64
	}{{"group", "group", 0}, {"supergroup", "supergroup", 0}, {"forum_topic", "supergroup", 77}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBotGroupFixture(t, tc.kind, tc.thread)
			f.join()
			f.seedResources()
			f.trustIfRequired()
			f.update(Row{"message": f.message()})
			if len(f.calls) != 1 || str(f.calls[0]["method"]) != "sendMessage" {
				t.Fatal("plain human keyword must send exactly one search reply")
			}
			f.assertSearchReply(object(f.calls[0]["params"]))
			session := f.session()
			if integer(session["telegram_user_id"]) != integer(f.from["id"]) || integer(session["message_id"]) != f.nextMessage || integer(session["page"]) != 1 {
				t.Fatal("search session ownership or message reference is incorrect")
			}
			callback := Row{"id": "group-page-fixture", "data": "s:" + str(session["id"]) + ":1:p2", "from": Row{"id": integer(f.from["id"]) + 1}, "message": Row{"chat": f.chat, "message_id": session["message_id"], "message_thread_id": f.thread}}
			f.calls = nil
			f.update(Row{"callback_query": callback})
			if len(f.calls) != 1 || str(f.calls[0]["method"]) != "answerCallbackQuery" || !boolean(object(f.calls[0]["params"])["show_alert"]) || !strings.Contains(str(object(f.calls[0]["params"])["text"]), "不能操作别人的") {
				t.Fatal("another group member was not refused with an alert")
			}
			if integer(f.session()["revision"]) != 1 {
				t.Fatal("another member changed the search session")
			}
			callback["from"] = f.from
			f.calls = nil
			f.update(Row{"callback_query": callback})
			if len(f.calls) != 2 || str(f.calls[1]["method"]) != "editMessageText" {
				t.Fatal("search owner could not turn the page")
			}
			params := object(f.calls[1]["params"])
			if integer(params["chat_id"]) != integer(f.chat["id"]) || integer(params["message_id"]) != integer(session["message_id"]) || integer(f.session()["page"]) != 2 {
				t.Fatal("owner pagination edited another message or did not advance")
			}
		})
	}
}

func TestBotGroupSearchSuspendsAndRecoversWithPermissions(t *testing.T) {
	f := newBotGroupFixture(t, "supergroup", 77)
	f.joinAs("member")
	f.seedResources()
	for _, text := range []string{f.keyword, "/search " + f.keyword, "/discover"} {
		f.calls = nil
		f.update(Row{"message": catalogMerge(f.message(), Row{"text": text})})
	}
	if count, err := cCount(f.a.DB, "SELECT COUNT(*) FROM ts_bot_sessions WHERE chat_id=?", f.chat["id"]); err != nil || count != 0 {
		t.Fatal("group with an ordinary bot account performed a search", count, err)
	}
	f.trustIfRequired()
	replaceRights := func(member Row) {
		t.Helper()
		old := f.botMember
		f.botMember = member
		f.calls = nil
		f.update(Row{"my_chat_member": Row{
			"chat": f.chat, "from": f.from, "old_chat_member": old, "new_chat_member": member,
		}})
		f.calls = nil
	}
	moderationMember := Row{
		"status": "administrator", "user": Row{"id": f.bot["id"], "is_bot": true},
		"can_delete_messages": true, "can_restrict_members": true, "can_pin_messages": true,
	}
	replaceRights(moderationMember)
	f.update(Row{"message": catalogMerge(f.message(), Row{"text": "/search " + f.keyword})})
	if count, err := cCount(f.a.DB, "SELECT COUNT(*) FROM ts_bot_sessions WHERE chat_id=?", f.chat["id"]); err != nil || count != 1 {
		t.Fatal("unneeded administrator rights blocked search", count, err)
	}
	if len(f.calls) == 0 {
		t.Fatal("restored administrator rights did not allow search")
	}
	f.assertSearchReply(object(f.calls[len(f.calls)-1]["params"]))
	session := f.session()
	// Revocation must stop page turns as well as fresh search, including when
	// the original result's search session would otherwise still be valid.
	replaceRights(catalogMerge(moderationMember, Row{"can_pin_messages": false}))
	f.update(Row{"callback_query": Row{
		"id": "permission-revoked-fixture", "data": "s:" + str(session["id"]) + ":1:p2",
		"from": f.from, "message": Row{"chat": f.chat, "message_id": session["message_id"], "message_thread_id": f.thread},
	}})
	if len(f.calls) != 1 || str(f.calls[0]["method"]) != "answerCallbackQuery" ||
		!boolean(object(f.calls[0]["params"])["show_alert"]) || integer(f.session()["revision"]) != 1 {
		t.Fatal("search page was not locked after a bot administrator permission was revoked")
	}
	replaceRights(moderationMember)
	f.update(Row{"callback_query": Row{
		"id": "permission-restored-fixture", "data": "s:" + str(session["id"]) + ":1:p2",
		"from": f.from, "message": Row{"chat": f.chat, "message_id": session["message_id"], "message_thread_id": f.thread},
	}})
	if integer(f.session()["revision"]) != 2 || integer(f.session()["page"]) != 2 {
		t.Fatal("search did not recover after the three moderation permissions were restored")
	}
}

func TestBotGroupSearchRefreshesStalePermissionsFailClosed(t *testing.T) {
	f := newBotGroupFixture(t, "supergroup", 0)
	f.join()
	ctx := context.Background()
	botID := integer(f.bot["id"])
	if err := f.a.requireGroupSearchPermissions(ctx, botID, f.chat); err != nil || len(f.calls) != 0 {
		t.Fatal("fresh permission event should satisfy the check without Telegram roundtrip", err)
	}
	expire := func() {
		t.Helper()
		if _, err := f.a.DB.Exec("UPDATE ts_bot_groups SET rights_checked_at=0 WHERE bot_id=? AND chat_id=?", botID, f.chat["id"]); err != nil {
			t.Fatal(err)
		}
	}
	expire()
	transport := f.a.TelegramCall
	f.a.TelegramCall = func(ctx context.Context, method string, params Row) (Row, error) {
		if method == "getChatMember" && integer(params["user_id"]) == botID {
			f.calls = append(f.calls, Row{"method": method, "params": decode(encode(params))})
			return nil, errors.New("fixture network unavailable")
		}
		return transport(ctx, method, params)
	}
	if err := f.a.requireGroupSearchPermissions(ctx, botID, f.chat); err == nil {
		t.Fatal("expired permissions permitted search during Telegram API failure")
	}
	if len(f.calls) == 0 || str(f.calls[len(f.calls)-1]["method"]) != "getChatMember" {
		t.Fatal("expired group administrator permissions were not refreshed")
	}
	f.a.TelegramCall = transport
	f.botMember = catalogMerge(fullGroupBotMember(f.bot, "administrator"), Row{"can_delete_messages": false})
	expire()
	if err := f.a.requireGroupSearchPermissions(ctx, botID, f.chat); err == nil {
		t.Fatal("live administrator rights loss was not enforced")
	}
	row, err := one(f.a.DB, "SELECT search_ready,missing_rights FROM ts_bot_groups WHERE bot_id=? AND chat_id=?", botID, f.chat["id"])
	if err != nil || boolean(row["search_ready"]) || strings.TrimSpace(str(row["missing_rights"])) == "" {
		t.Fatal("missing permissions were not persisted", err)
	}
	f.botMember = fullGroupBotMember(f.bot, "administrator")
	expire()
	if err := f.a.requireGroupSearchPermissions(ctx, botID, f.chat); err != nil {
		t.Fatal("restored administrator permissions were not accepted", err)
	}
}

func TestBotGroupIgnoresBotsAndServiceMessages(t *testing.T) {
	f := newBotGroupFixture(t, "supergroup", 0)
	f.join()
	if _, err := f.a.DB.Exec("UPDATE ts_bot_groups SET welcome_enabled=0 WHERE bot_id=? AND chat_id=?", f.bot["id"], f.chat["id"]); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		update Row
	}{
		{"third_party_bot", Row{"message": catalogMerge(f.message(), Row{"from": Row{"id": integer(f.from["id"]) + 1, "is_bot": true}})}},
		{"own_bot", Row{"message": catalogMerge(f.message(), Row{"from": Row{"id": f.bot["id"], "is_bot": true}})}},
		{"new_member_service", Row{"message": catalogMerge(f.message(), Row{"text": "", "new_chat_members": []Row{{"id": integer(f.from["id"]) + 1}}})}},
		{"left_member_service", Row{"message": catalogMerge(f.message(), Row{"text": "", "left_chat_member": Row{"id": integer(f.from["id"]) + 1}})}},
		{"pinned_message_service", Row{"message": catalogMerge(f.message(), Row{"text": "", "pinned_message": f.message()})}},
		{"forum_topic_service", Row{"message": catalogMerge(f.message(), Row{"text": "", "forum_topic_created": Row{"name": "Fixture topic", "icon_color": 0}})}},
		{"caption_only", Row{"message": catalogMerge(f.message(), Row{"text": "", "caption": f.keyword, "photo": []Row{{"file_id": "fixture"}}})}},
		{"automatic_forward", Row{"message": catalogMerge(f.message(), Row{"is_automatic_forward": true})}},
		{"anonymous_sender", Row{"message": catalogMerge(f.message(), Row{"sender_chat": f.chat})}},
		{"channel_sender", Row{"message": catalogMerge(f.message(), Row{"sender_chat": Row{"id": integer(f.chat["id"]) - 1, "type": "channel"}})}},
		{"missing_human_identity", Row{"message": catalogMerge(f.message(), Row{"from": Row{}})}},
		{"edited_text", Row{"edited_message": f.message()}},
		{"channel_post", Row{"channel_post": f.message()}},
		{"edited_channel_post", Row{"edited_channel_post": f.message()}},
		{"other_bot_command", Row{"message": catalogMerge(f.message(), Row{"text": "/search@unrelated_fixture_bot " + f.keyword})}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f.update(tc.update)
			if len(f.calls) != 0 {
				t.Fatal("ignored message produced a Telegram interaction")
			}
		})
	}
	sessions, err := cCount(f.a.DB, "SELECT COUNT(*) FROM ts_bot_sessions WHERE chat_id=?", f.chat["id"])
	logs, logErr := cCount(f.a.DB, "SELECT COUNT(*) FROM ts_search_logs WHERE query=?", f.keyword)
	if err != nil || logErr != nil || sessions != 0 || logs != 0 {
		t.Fatal("ignored messages reached the search path", err, logErr)
	}
}

func TestBotGroupCaptchaResumesOriginalTopicSearch(t *testing.T) {
	f := newBotGroupFixture(t, "supergroup", 77)
	f.join()
	f.seedResources()
	// Only this synthetic group row is changed; global security settings stay intact.
	_, err := f.a.DB.Exec("UPDATE ts_bot_groups SET verify_mode='button' WHERE bot_id=? AND chat_id=?", f.bot["id"], f.chat["id"])
	if err != nil {
		t.Fatal(err)
	}
	if str(f.a.securityPolicy(integer(f.bot["id"]), integer(f.chat["id"]))["mode"]) != "button" {
		t.Skip("global policy disallows per-group button verification; real settings are preserved")
	}
	f.update(Row{"message": f.message()})
	count, _ := cCount(f.a.DB, "SELECT COUNT(*) FROM ts_bot_sessions WHERE chat_id=?", f.chat["id"])
	if count != 0 || len(f.calls) != 1 || str(f.calls[0]["method"]) != "sendMessage" {
		t.Fatal("unverified keyword should issue one challenge before searching")
	}
	challenge, err := one(f.a.DB, "SELECT * FROM ts_bot_verifications WHERE bot_id=? AND chat_id=? AND user_id=?", f.bot["id"], f.chat["id"], f.from["id"])
	if err != nil || challenge == nil || str(challenge["state"]) != "pending" || str(challenge["pending_query"]) != f.keyword {
		t.Fatal("challenge did not retain the original keyword", err)
	}
	key := ""
	for choice := range object(decode(str(challenge["payload"]))["choices"]) {
		key = choice
	}
	if len(key) != 12 {
		t.Fatal("button verification did not expose its callback choice")
	}
	callback := Row{"id": "group-verify-fixture", "data": "v:" + str(challenge["challenge_id"]) + ":" + key, "from": Row{"id": integer(f.from["id"]) + 1}, "message": Row{"chat": f.chat, "message_id": challenge["message_id"], "message_thread_id": f.thread}}
	f.calls = nil
	f.update(Row{"callback_query": callback})
	if len(f.calls) != 1 || !boolean(object(f.calls[0]["params"])["show_alert"]) || !strings.Contains(str(object(f.calls[0]["params"])["text"]), "别人的验证") {
		t.Fatal("another member completed the captcha")
	}
	callback["from"] = f.from
	f.calls = nil
	f.update(Row{"callback_query": callback})
	if len(f.calls) != 3 || str(f.calls[2]["method"]) != "sendMessage" {
		t.Fatal("verified human did not resume the original search")
	}
	f.assertSearchReply(object(f.calls[2]["params"]))
	f.session()
	f.calls = nil
	f.update(Row{"callback_query": callback})
	if len(f.calls) != 1 || str(f.calls[0]["method"]) != "answerCallbackQuery" {
		t.Fatal("replayed captcha executed the search again")
	}
	f.session()
}

func TestBotGroupModerationStopsLinkButAllowsKeyword(t *testing.T) {
	f := newBotGroupFixture(t, "supergroup", 0)
	f.join()
	f.seedResources()
	f.trustIfRequired()
	if _, err := f.a.DB.Exec("UPDATE ts_bot_groups SET ad_mode='links' WHERE bot_id=? AND chat_id=?", f.bot["id"], f.chat["id"]); err != nil {
		t.Fatal(err)
	}
	f.update(Row{"message": catalogMerge(f.message(), Row{"text": "https://fixture.invalid/advert"})})
	if len(f.calls) != 2 || str(f.calls[0]["method"]) != "getChatMember" || str(f.calls[1]["method"]) != "deleteMessage" {
		t.Fatal("member advertising link did not pass through moderation")
	}
	if count, _ := cCount(f.a.DB, "SELECT COUNT(*) FROM ts_bot_sessions WHERE chat_id=?", f.chat["id"]); count != 0 {
		t.Fatal("moderated advertisement also triggered a search")
	}
	f.calls = nil
	f.update(Row{"message": f.message()})
	if len(f.calls) != 1 || str(f.calls[0]["method"]) != "sendMessage" {
		t.Fatal("moderation blocked an ordinary keyword")
	}
	f.assertSearchReply(object(f.calls[0]["params"]))
}

func (f *botGroupFixture) pendingAdmission() {
	f.t.Helper()
	if _, err := f.a.DB.Exec("UPDATE ts_bot_groups SET join_verify_mode='button' WHERE bot_id=? AND chat_id=?", f.bot["id"], f.chat["id"]); err != nil {
		f.t.Fatal(err)
	}
	_, err := catalogInsert(f.a.DB, "bot_join_challenges", Row{
		"bot_id": f.bot["id"], "chat_id": f.chat["id"], "user_id": f.from["id"],
		"challenge_id": randomHex(16), "state": "pending", "method": "button",
		"answer_hashes": "[]", "payload": "{}", "user_profile": encode(f.from),
		"chat_profile": encode(f.chat), "expected_permissions": "{}",
		"expires_at": future(time.Minute), "created_at": now(), "updated_at": now(),
	})
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *botGroupFixture) assertAdmissionRefusal() {
	f.t.Helper()
	if len(f.calls) != 1 || str(f.calls[0]["method"]) != "answerCallbackQuery" ||
		!boolean(object(f.calls[0]["params"])["show_alert"]) ||
		str(object(f.calls[0]["params"])["text"]) != groupSearchVerificationRequired {
		f.t.Fatal("pending admission must only receive a callback alert")
	}
}

func TestBotGroupRejoinCannotUseOldSearchButtons(t *testing.T) {
	f := newBotGroupFixture(t, "supergroup", 0)
	f.join()
	f.seedResources()
	f.trustIfRequired()
	f.update(Row{"message": f.message()})
	session := f.session()
	// A fresh admission is required after leaving and rejoining. The old
	// search message and its still-valid token remain in the chat.
	f.pendingAdmission()
	for _, action := range []string{"p2", "tchannel", "f1", "l" + str(f.resourceIDs[0])} {
		t.Run(action, func(t *testing.T) {
			f.calls = nil
			f.update(Row{"callback_query": Row{
				"id": "old-search-after-rejoin", "data": "s:" + str(session["id"]) + ":1:" + action,
				"from": f.from, "message": Row{"chat": f.chat, "message_id": session["message_id"]},
			}})
			f.assertAdmissionRefusal()
			if integer(f.session()["revision"]) != 1 {
				t.Fatal("old button changed the search session during admission")
			}
		})
	}
	votes, err := cCount(f.a.DB, "SELECT COUNT(*) FROM ts_resource_likes WHERE user_id=?", f.userID)
	if err != nil || votes != 0 {
		t.Fatal("old recommendation button registered a vote during admission", err)
	}
	f.calls = nil
	err = f.a.startSearch(context.Background(), f.message(), f.keyword, "")
	var de *DomainError
	if !errors.As(err, &de) || de.Status != 403 || len(f.calls) != 0 {
		t.Fatal("direct search entry bypassed admission", err)
	}
}

func TestBotGroupRejoinCannotResumeOldSearchCaptcha(t *testing.T) {
	f := newBotGroupFixture(t, "supergroup", 77)
	f.join()
	f.seedResources()
	if _, err := f.a.DB.Exec("UPDATE ts_bot_groups SET verify_mode='button' WHERE bot_id=? AND chat_id=?", f.bot["id"], f.chat["id"]); err != nil {
		t.Fatal(err)
	}
	if str(f.a.securityPolicy(integer(f.bot["id"]), integer(f.chat["id"]))["mode"]) != "button" {
		t.Skip("global policy disallows per-group button verification; real settings are preserved")
	}
	f.update(Row{"message": f.message()})
	challenge, err := one(f.a.DB, "SELECT * FROM ts_bot_verifications WHERE bot_id=? AND chat_id=? AND user_id=?", f.bot["id"], f.chat["id"], f.from["id"])
	if err != nil || challenge == nil || str(challenge["state"]) != "pending" {
		t.Fatal("search captcha was not issued", err)
	}
	key := ""
	for choice := range object(decode(str(challenge["payload"]))["choices"]) {
		key = choice
	}
	if key == "" {
		t.Fatal("search captcha has no answer choice")
	}
	f.pendingAdmission()
	f.calls = nil
	f.update(Row{"callback_query": Row{
		"id": "old-captcha-after-rejoin", "data": "v:" + str(challenge["challenge_id"]) + ":" + key,
		"from": f.from, "message": Row{"chat": f.chat, "message_id": challenge["message_id"], "message_thread_id": f.thread},
	}})
	f.assertAdmissionRefusal()
	after, err := one(f.a.DB, "SELECT state FROM ts_bot_verifications WHERE id=?", challenge["id"])
	if err != nil || str(after["state"]) != "pending" {
		t.Fatal("old search captcha was consumed before admission", err)
	}
	f.calls = nil
	err = f.a.resumeSecurity(context.Background(), challenge)
	var de *DomainError
	if !errors.As(err, &de) || de.Status != 403 || len(f.calls) != 0 {
		t.Fatal("restored search bypassed admission", err)
	}
	count, err := cCount(f.a.DB, "SELECT COUNT(*) FROM ts_bot_sessions WHERE chat_id=?", f.chat["id"])
	if err != nil || count != 0 {
		t.Fatal("old search captcha created a result after rejoin", err)
	}
}
