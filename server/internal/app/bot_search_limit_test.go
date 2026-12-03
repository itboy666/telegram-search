package app

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestBotSearchLengthBoundary(t *testing.T) {
	tests := []struct {
		name    string
		keyword string
		tooLong bool
	}{
		{"empty", "", false},
		{"ten_chinese", strings.Repeat("中", 10), false},
		{"eleven_chinese", strings.Repeat("中", 11), true},
		{"twenty_ascii", strings.Repeat("a", 20), false},
		{"twenty_one_ascii", strings.Repeat("a", 21), true},
		{"mixed_at_limit", strings.Repeat("中", 9) + "ab", false},
		{"mixed_over_limit", strings.Repeat("中", 9) + "abc", true},
		{"trim_outer_whitespace", " \t" + strings.Repeat("中", 10) + "\n　", false},
		{"internal_space_counts", strings.Repeat("中", 5) + " " + strings.Repeat("中", 5), true},
		{"fullwidth_at_limit", strings.Repeat("Ａ", 10), false},
		{"fullwidth_over_limit", strings.Repeat("Ａ", 11), true},
		{"halfwidth_at_limit", strings.Repeat("ｱ", 20), false},
		{"halfwidth_over_limit", strings.Repeat("ｱ", 21), true},
		{"ambiguous_width_at_limit", strings.Repeat("é", 20), false},
		{"ambiguous_width_over_limit", strings.Repeat("é", 21), true},
		{"emoji_at_limit", strings.Repeat("😀", 10), false},
		{"emoji_over_limit", strings.Repeat("😀", 11), true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := botSearchTooLong(tc.keyword); got != tc.tooLong {
				t.Fatalf("keyword %q tooLong=%t, want %t", tc.keyword, got, tc.tooLong)
			}
		})
	}
}

func TestRejectLongBotSearchPermissionsAndFallback(t *testing.T) {
	tests := []struct {
		name         string
		chatType     string
		member       Row
		memberErr    error
		deleteResult Row
		deleteErr    error
		messageID    int64
		keyword      string
		wantMethods  []string
	}{
		{name: "short_input", chatType: "supergroup", messageID: 101, keyword: "服务器"},
		{name: "private_warning", chatType: "private", messageID: 101, wantMethods: []string{"sendMessage"}},
		{name: "group_admin_delete", chatType: "group", member: Row{"status": "administrator"}, messageID: 101, deleteResult: Row{"ok": true}, wantMethods: []string{"getChatMember", "deleteMessage"}},
		{name: "supergroup_admin_delete", chatType: "supergroup", member: Row{"status": "administrator", "can_delete_messages": true}, messageID: 101, deleteResult: Row{"ok": true}, wantMethods: []string{"getChatMember", "deleteMessage"}},
		{name: "supergroup_admin_without_delete_permission", chatType: "supergroup", member: Row{"status": "administrator", "can_delete_messages": false}, messageID: 101, wantMethods: []string{"getChatMember", "sendMessage"}},
		{name: "ordinary_member", chatType: "supergroup", member: Row{"status": "member"}, messageID: 101, wantMethods: []string{"getChatMember", "sendMessage"}},
		{name: "permission_lookup_failed", chatType: "supergroup", memberErr: errors.New("network failure"), messageID: 101, wantMethods: []string{"getChatMember", "sendMessage"}},
		{name: "delete_denied", chatType: "supergroup", member: Row{"status": "administrator", "can_delete_messages": true}, messageID: 101, deleteErr: &TelegramError{Code: 403, Description: "Forbidden"}, wantMethods: []string{"getChatMember", "deleteMessage", "sendMessage"}},
		{name: "delete_network_failed", chatType: "supergroup", member: Row{"status": "administrator", "can_delete_messages": true}, messageID: 101, deleteErr: errors.New("network failure"), wantMethods: []string{"getChatMember", "deleteMessage", "sendMessage"}},
		{name: "delete_not_confirmed", chatType: "supergroup", member: Row{"status": "administrator", "can_delete_messages": true}, messageID: 101, deleteResult: Row{"ok": false}, wantMethods: []string{"getChatMember", "deleteMessage", "sendMessage"}},
		{name: "already_deleted", chatType: "supergroup", member: Row{"status": "administrator", "can_delete_messages": true}, messageID: 101, deleteErr: &TelegramError{Code: 400, Description: "Bad Request: message to delete not found"}, wantMethods: []string{"getChatMember", "deleteMessage"}},
		{name: "missing_message_id", chatType: "supergroup", messageID: 0, wantMethods: []string{"sendMessage"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			const botID, userID, threadID = int64(999), int64(123), int64(7)
			chatID := int64(-456)
			if tc.chatType == "private" {
				chatID = userID
			}
			keyword := tc.keyword
			if keyword == "" {
				keyword = strings.Repeat("中", 11)
			}
			m := Row{
				"chat": Row{"id": chatID, "type": tc.chatType}, "from": Row{"id": userID},
				"message_id": tc.messageID, "message_thread_id": threadID, "text": keyword,
			}
			var methods []string
			a := &App{TelegramCall: func(_ context.Context, method string, p Row) (Row, error) {
				methods = append(methods, method)
				if integer(p["chat_id"]) != chatID {
					t.Fatal("API call targeted a different chat")
				}
				switch method {
				case "getChatMember":
					if integer(p["user_id"]) != botID {
						t.Fatal("permission lookup must inspect the bot, not the sender")
					}
					return tc.member, tc.memberErr
				case "deleteMessage":
					if tc.messageID <= 0 || integer(p["message_id"]) != tc.messageID {
						t.Fatal("deletion must target the original user message")
					}
					return tc.deleteResult, tc.deleteErr
				case "sendMessage":
					reply := object(p["reply_parameters"])
					if str(p["text"]) != botSearchLengthWarning || integer(p["message_thread_id"]) != threadID {
						t.Fatal("length warning or original topic was lost")
					}
					if tc.messageID > 0 && (integer(reply["message_id"]) != tc.messageID || !boolean(reply["allow_sending_without_reply"])) {
						t.Fatal("warning must reply safely to the original user message")
					}
					if tc.messageID == 0 && p["reply_parameters"] != nil {
						t.Fatal("message without an ID must not acquire a reply target")
					}
					return Row{"message_id": 102}, nil
				default:
					t.Fatalf("unexpected Telegram method %s", method)
					return nil, nil
				}
			}}
			handled, err := a.rejectLongBotSearch(context.Background(), m, botID, keyword)
			if err != nil || handled != (tc.keyword == "") {
				t.Fatalf("handled=%t, err=%v", handled, err)
			}
			if !slices.Equal(methods, tc.wantMethods) {
				t.Fatalf("methods=%v, want %v", methods, tc.wantMethods)
			}
		})
	}
}

func TestRejectLongBotSearchWarningSendFailure(t *testing.T) {
	sendErr := errors.New("message delivery failed")
	a := &App{TelegramCall: func(_ context.Context, method string, _ Row) (Row, error) {
		if method != "sendMessage" {
			t.Fatalf("unexpected method %s for private search", method)
		}
		return nil, sendErr
	}}
	handled, err := a.rejectLongBotSearch(context.Background(), Row{
		"chat": Row{"id": 123, "type": "private"}, "from": Row{"id": 123}, "message_id": 101,
	}, 999, strings.Repeat("中", 11))
	if !handled || !errors.Is(err, sendErr) {
		t.Fatalf("warning send error was swallowed: handled=%t, err=%v", handled, err)
	}
}

func TestRejectLongBotSearchWarningMissingReply(t *testing.T) {
	calls := 0
	a := &App{TelegramCall: func(_ context.Context, method string, p Row) (Row, error) {
		calls++
		if method != "sendMessage" || integer(p["chat_id"]) != 123 ||
			integer(p["message_thread_id"]) != 7 || str(p["text"]) != botSearchLengthWarning {
			t.Fatal("warning retry changed its recipient, topic or text")
		}
		if calls == 1 {
			if integer(object(p["reply_parameters"])["message_id"]) != 101 {
				t.Fatal("first warning must reference the original message")
			}
			return nil, &TelegramError{Code: 400, Description: "Bad Request: message to be replied not found"}
		}
		if calls != 2 || p["reply_parameters"] != nil {
			t.Fatal("warning must retry once without the missing reply target")
		}
		return Row{"message_id": 102}, nil
	}}
	handled, err := a.rejectLongBotSearch(context.Background(), Row{
		"chat": Row{"id": 123, "type": "private"}, "from": Row{"id": 123},
		"message_id": 101, "message_thread_id": 7,
	}, 999, strings.Repeat("中", 11))
	if !handled || err != nil || calls != 2 {
		t.Fatalf("missing-reply fallback failed: handled=%t, calls=%d, err=%v", handled, calls, err)
	}
}

func TestBotSearchLengthMySQLRejectsBeforeSearchAndCaptcha(t *testing.T) {
	for _, chatType := range []string{"private", "supergroup"} {
		for _, command := range []bool{false, true} {
			name := chatType + "/plain"
			if command {
				name = chatType + "/command"
			}
			t.Run(name, func(t *testing.T) {
				f := newBotGroupFixture(t, chatType, 7)
				if chatType == "private" {
					f.chat["id"] = f.from["id"]
				} else {
					f.join()
					if _, err := f.a.DB.Exec("UPDATE ts_bot_groups SET ad_mode='off',flood_limit=0,message_max_chars=0,block_media=0,block_forwards=0,join_verify_mode='off' WHERE bot_id=? AND chat_id=?", f.bot["id"], f.chat["id"]); err != nil {
						t.Fatal(err)
					}
				}
				f.keyword = "超长搜索测试_" + randomHex(8)
				message := f.message()
				if command {
					message["text"] = "/search@" + str(f.bot["username"]) + " " + f.keyword
				}
				f.update(Row{"message": message})
				for _, table := range []string{"bot_sessions", "bot_verifications"} {
					n, err := cCount(f.a.DB, "SELECT COUNT(*) FROM ts_"+table+" WHERE chat_id=?", f.chat["id"])
					if err != nil || n != 0 {
						t.Fatalf("rejected keyword created %s rows: %d, %v", table, n, err)
					}
				}
				n, err := cCount(f.a.DB, "SELECT COUNT(*) FROM ts_search_logs WHERE query=?", f.keyword)
				if err != nil || n != 0 {
					t.Fatalf("rejected keyword reached catalog search: %d, %v", n, err)
				}
				if chatType == "supergroup" {
					if len(f.calls) != 2 || str(f.calls[0]["method"]) != "getChatMember" ||
						str(f.calls[1]["method"]) != "deleteMessage" ||
						integer(object(f.calls[1]["params"])["message_id"]) != integer(message["message_id"]) {
						t.Fatalf("expected only bot permission lookup and original message deletion, got %v", f.calls)
					}
				} else if len(f.calls) != 1 || str(f.calls[0]["method"]) != "sendMessage" ||
					str(object(f.calls[0]["params"])["text"]) != botSearchLengthWarning {
					t.Fatalf("expected a private length warning, got %v", f.calls)
				}
			})
		}
	}
}

func TestBotSearchLengthMySQLWarnsInGroupWithNoAdminRights(t *testing.T) {
	f := newBotGroupFixture(t, "supergroup", 7)
	f.joinAs("member")
	f.keyword = "超长搜索测试_" + randomHex(8)
	for _, text := range []string{f.keyword, "/search " + f.keyword} {
		f.calls = nil
		f.update(Row{"message": catalogMerge(f.message(), Row{"text": text})})
		if len(f.calls) != 2 || str(f.calls[0]["method"]) != "getChatMember" ||
			str(f.calls[1]["method"]) != "sendMessage" ||
			str(object(f.calls[1]["params"])["text"]) != botSearchLengthWarning {
			t.Fatalf("group lacking administrator rights must still receive the length warning: %v", f.calls)
		}
	}
	for _, table := range []string{"bot_sessions", "bot_verifications"} {
		n, err := cCount(f.a.DB, "SELECT COUNT(*) FROM ts_"+table+" WHERE chat_id=?", f.chat["id"])
		if err != nil || n != 0 {
			t.Fatalf("rejected keyword created %s rows: %d, %v", table, n, err)
		}
	}
}

func TestBotSearchLengthMySQLCommandCountsOnlyKeyword(t *testing.T) {
	for _, chatType := range []string{"private", "supergroup"} {
		t.Run(chatType, func(t *testing.T) {
			f := newBotGroupFixture(t, chatType, 7)
			if chatType == "private" {
				f.chat["id"] = f.from["id"]
			} else {
				f.join()
			}
			f.keyword = "服务器_" + randomHex(6) + "x"
			if botSearchTooLong(f.keyword) || !botSearchTooLong(f.keyword+"x") {
				t.Fatal("fixture keyword must be exactly at the permitted width")
			}
			f.seedResources()
			f.trustIfRequired()
			m := f.message()
			m["text"] = "/search@" + str(f.bot["username"]) + " " + f.keyword
			f.update(Row{"message": m})
			session := f.session()
			if str(session["query"]) != f.keyword || integer(session["message_id"]) == 0 {
				t.Fatal("legal keyword was rejected because the command prefix was counted")
			}
			if len(f.calls) != 1 || str(f.calls[0]["method"]) != "sendMessage" {
				t.Fatalf("legal keyword should search without checking deletion permissions: %v", f.calls)
			}
			f.assertSearchReply(object(f.calls[0]["params"]))
		})
	}
}
