package app

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestBotDefaultAdministratorRightsMatchChatCapabilities(t *testing.T) {
	group := botDefaultAdministratorRights(false)
	// The proposed permissions must satisfy the actual admission checks, for
	// both ordinary groups and supergroups with topics enabled.
	for _, chat := range []Row{{"type": "group"}, {"type": "supergroup", "is_forum": true}} {
		member := catalogMerge(group, Row{"status": "administrator"})
		if missing := groupAdminMissingRights(chat, member); len(missing) != 0 {
			t.Fatalf("group invitation omits required permissions: %v", missing)
		}
	}
	for _, key := range []string{"can_post_messages", "can_edit_messages", "can_manage_direct_messages", "can_send_messages"} {
		if _, exists := group[key]; exists {
			t.Fatalf("group invitation contains inapplicable permission %s", key)
		}
	}
	channel := botDefaultAdministratorRights(true)
	if !boolean(channel["can_post_messages"]) || !boolean(channel["can_edit_messages"]) {
		t.Fatal("channel invitation must request both posting and editing messages")
	}
	for key, value := range channel {
		if _, ok := value.(bool); !ok {
			t.Fatalf("administrator permission %s is not a Boolean", key)
		}
		if key != "can_manage_chat" && key != "can_post_messages" && key != "can_edit_messages" && boolean(value) {
			t.Fatalf("channel invitation requests unnecessary permission %s", key)
		}
	}
	for _, key := range []string{"can_pin_messages", "can_manage_topics", "can_manage_tags", "can_send_messages"} {
		if _, exists := channel[key]; exists {
			t.Fatalf("channel invitation contains inapplicable permission %s", key)
		}
	}
	if boolean(group["is_anonymous"]) || boolean(channel["is_anonymous"]) {
		t.Fatal("bot invitation must not request anonymous administrator identity")
	}
}

func TestBotAdministratorRightsSynchronizationFailureAndRecovery(t *testing.T) {
	for _, target := range []bool{false, true} {
		t.Run(map[bool]string{false: "group", true: "channel"}[target], func(t *testing.T) {
			failure := &TelegramError{Code: 429, RetryAfter: 37, Description: "fixture rate limit"}
			fail := true
			calls := []Row{}
			a := &App{}
			a.TelegramCall = func(_ context.Context, method string, params Row) (Row, error) {
				if method != "setMyDefaultAdministratorRights" {
					t.Fatal("unexpected API call", method)
				}
				calls = append(calls, decode(encode(params)))
				if fail && boolean(params["for_channels"]) == target {
					return nil, failure
				}
				return Row{"ok": true}, nil
			}
			err := a.syncBotAdministratorRights(context.Background())
			var telegramError *TelegramError
			if !errors.Is(err, failure) || !errors.As(err, &telegramError) || telegramError.RetryAfter != 37 {
				t.Fatal("permission synchronization lost retry metadata", err)
			}
			scope := map[bool]string{false: "群组", true: "频道"}[target]
			if !strings.Contains(err.Error(), scope) || len(calls) != map[bool]int{false: 1, true: 2}[target] {
				t.Fatal("permission synchronization did not stop at the failed scope", err, calls)
			}
			fail, calls = false, nil
			if err = a.syncBotAdministratorRights(context.Background()); err != nil {
				t.Fatal(err)
			}
			if len(calls) != 2 || boolean(calls[0]["for_channels"]) || !boolean(calls[1]["for_channels"]) {
				t.Fatal("retry did not synchronize both chat scopes")
			}
			for i, call := range calls {
				expected := botDefaultAdministratorRights(i == 1)
				if encode(call["rights"]) != encode(expected) {
					t.Fatal("unexpected default administrator rights", call)
				}
			}
		})
	}
}

func TestBotAdministratorRightsSynchronizationRequiresConfirmation(t *testing.T) {
	for _, result := range []Row{nil, {}, {"ok": false}} {
		a := &App{TelegramCall: func(context.Context, string, Row) (Row, error) { return result, nil }}
		if err := a.syncBotAdministratorRights(context.Background()); err == nil {
			t.Fatal("unconfirmed permission update was accepted")
		}
	}
}
