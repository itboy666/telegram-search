package app

import (
	"errors"
	"testing"
)

func channelNoticeUnitRow() Row {
	return Row{"bot_id": int64(123), "chat_id": int64(-100456), "message_id": int64(10),
		"notice_message_id": int64(20), "notice_state": "countdown", "notice_delete_at": int64(6000),
		"attempts": int64(0)}
}

func TestChannelNoticeTargetsOnlyReturnedNoticeID(t *testing.T) {
	row := channelNoticeUnitRow()
	for _, at := range []int64{1000, 2000, 3000, 4000, 5000, 6000, 12000} {
		method, params, err := channelNoticeAction(row, at)
		if err != nil || integer(params["message_id"]) != 20 {
			t.Fatalf("unsafe target at %d: %s %#v %v", at, method, params, err)
		}
		if at >= 6000 && method != "deleteMessage" {
			t.Fatalf("expired notice was not deleted: %s", method)
		}
		if at < 6000 && (method != "editMessageText" || str(params["text"]) != channelNoticeText((6000-at+999)/1000)) {
			t.Fatalf("incorrect countdown at %d: %#v", at, params)
		}
	}
	for _, id := range []int64{0, -1, 10} {
		row["notice_message_id"] = id
		for _, at := range []int64{1000, 6000} {
			method, _, err := channelNoticeAction(row, at)
			if err == nil || method != "" {
				t.Fatalf("invalid notice ID %d allowed %s", id, method)
			}
		}
	}
}

func TestChannelNoticeSendIsQuietAndRecordsOnlyValidID(t *testing.T) {
	row := channelNoticeUnitRow()
	row["notice_state"], row["notice_message_id"] = "sending", nil
	method, params, err := channelNoticeAction(row, 1000)
	if err != nil || method != "sendMessage" || !boolean(params["disable_notification"]) ||
		str(params["text"]) != "该帖子已收录，消息将在5秒后自动删除！" ||
		integer(object(params["reply_parameters"])["message_id"]) != 10 ||
		!boolean(object(params["reply_parameters"])["allow_sending_without_reply"]) {
		t.Fatalf("incorrect send request: %s %#v %v", method, params, err)
	}
	for _, id := range []int64{0, -1, 10} {
		change := channelNoticeResult(row, method, Row{"message_id": id}, nil, 1000)
		if str(change["notice_state"]) != "uncertain" || change["notice_message_id"] != nil {
			t.Fatalf("invalid send response authorized cleanup: %#v", change)
		}
	}
	change := channelNoticeResult(row, method, Row{"message_id": 25}, nil, 1000)
	if str(change["notice_state"]) != "countdown" || integer(change["notice_message_id"]) != 25 ||
		integer(change["notice_delete_at"]) != 6000 || integer(change["next_attempt_at"]) != 2000 {
		t.Fatalf("incorrect persisted send result: %#v", change)
	}
}

func TestChannelNoticeRetryNeverResendsAmbiguousSends(t *testing.T) {
	row := channelNoticeUnitRow()
	for _, failure := range []error{errors.New("connection interrupted"), &TelegramError{Code: 500, Description: "internal error"}} {
		got := channelNoticeResult(row, "sendMessage", nil, failure, 1000)
		if str(got["notice_state"]) != "uncertain" || integer(got["next_attempt_at"]) != 0 {
			t.Fatalf("ambiguous send was scheduled again: %#v", got)
		}
	}
	for _, method := range []string{"sendMessage", "editMessageText", "deleteMessage"} {
		got := channelNoticeResult(row, method, nil, &TelegramError{Code: 429, RetryAfter: 17}, 1000)
		state := "countdown"
		if method == "sendMessage" {
			state = "pending"
		}
		if str(got["notice_state"]) != state || integer(got["next_attempt_at"]) != 18000 || got["notice_delete_at"] != nil {
			t.Fatalf("flood wait not respected for %s: %#v", method, got)
		}
	}
}

func TestChannelNoticeEditFailureStillSchedulesDelete(t *testing.T) {
	row := channelNoticeUnitRow()
	got := channelNoticeResult(row, "editMessageText", nil, &TelegramError{Code: 400, Description: "message can't be edited"}, 2000)
	if str(got["notice_state"]) != "countdown" || integer(got["next_attempt_at"]) != 6000 {
		t.Fatalf("edit rejection lost deletion task: %#v", got)
	}
	got = channelNoticeResult(row, "editMessageText", nil, &TelegramError{Code: 400, Description: "message is not modified"}, 2000)
	if str(got["notice_state"]) != "countdown" || integer(got["next_attempt_at"]) != 3000 {
		t.Fatalf("unchanged edit lost task: %#v", got)
	}
	got = channelNoticeResult(row, "deleteMessage", nil, &TelegramError{Code: 400, Description: "message to delete not found"}, 6000)
	if str(got["notice_state"]) != "done" {
		t.Fatalf("already deleted message kept retrying: %#v", got)
	}
	got = channelNoticeResult(row, "deleteMessage", Row{"ok": true}, nil, 6000)
	if str(got["notice_state"]) != "done" || integer(got["next_attempt_at"]) != 0 {
		t.Fatalf("successful delete did not finish: %#v", got)
	}
	got = channelNoticeResult(row, "deleteMessage", Row{"ok": false}, nil, 6000)
	if str(got["notice_state"]) != "countdown" || integer(got["next_attempt_at"]) <= 6000 {
		t.Fatalf("unconfirmed delete lost cleanup task: %#v", got)
	}
}

func TestChannelNoticeEditSchedulesDeadlineBoundaries(t *testing.T) {
	row := channelNoticeUnitRow()
	for _, step := range []struct {
		at, want int64
	}{
		{2000, 3000},
		{2190, 3000}, // API response latency must not push this to 3190.
		{2999, 3000},
		{3000, 4000},
		{4550, 5000},
		{5999, 6000},
		{6000, 6000},
		{6300, 6300}, // A slow edit never postpones an overdue deletion.
	} {
		for _, failure := range []error{nil, &TelegramError{Code: 400, Description: "message is not modified"}} {
			got := channelNoticeResult(row, "editMessageText", Row{}, failure, step.at)
			if integer(got["next_attempt_at"]) != step.want {
				t.Fatalf("edit at %d: next=%v want=%d", step.at, got["next_attempt_at"], step.want)
			}
		}
	}
}
