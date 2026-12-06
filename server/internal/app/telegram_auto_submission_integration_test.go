package app

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWebTelegramAutoSubmissionMySQL(t *testing.T) {
	a := newCatalogKeywordSearchFixture(t)
	a.Mux = http.NewServeMux()
	a.registerUserCatalog()
	handler := a.Handler()

	user := commerceTestUser(t, a)
	category, err := catalogInsert(a.DB, "categories", Row{"name": "自动收录测试", "created_at": now()})
	if err != nil {
		t.Fatal(err)
	}
	token, csrf := randomHex(32), randomHex(24)
	if _, err = cTx(a, func(tx *sql.Tx) (Row, error) {
		return nil, insertSession(tx, "user", user, token, csrf)
	}); err != nil {
		t.Fatal(err)
	}

	const botURL = "https://t.me/fixture_lookup_bot"
	const videoURL = "https://t.me/fixture_media/15"
	const websiteURL = "https://example.com/auto-submit-fixture"
	const manualURL = "https://t.me/fixture_manually_typed"
	const unavailableURL = "https://t.me/fixture_unavailable"
	const quotaUnavailableURL = "https://t.me/fixture_quota_unavailable"
	fetches := 0
	a.HTTP = &http.Client{Transport: commerceFixtureTransport(func(r *http.Request) (*http.Response, error) {
		fetches++
		if r.Method != http.MethodGet || r.URL.Host != "t.me" {
			return nil, fmt.Errorf("unexpected preview request: %s %s", r.Method, r.URL)
		}
		var markup string
		switch r.URL.String() {
		case botURL:
			markup = `<div class="tgme_page_title">公开机器人标题</div>
				<div class="tgme_page_description">公开机器人介绍</div>
				<div class="tgme_page_action"><a class="tgme_action_button_new" href="tg://resolve?domain=fixture_lookup_bot">Start Bot</a></div>`
		case videoURL + "?embed=1&mode=tme":
			markup = `<div class="tgme_widget_message" data-post="fixture_media/15">
				<div class="tgme_widget_message_video_player"></div>
				<div class="tgme_widget_message_text">公开视频标题</div></div>`
		case unavailableURL, quotaUnavailableURL:
			markup = `<title>Telegram</title>`
		default:
			return nil, fmt.Errorf("unexpected preview URL: %s", r.URL)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(markup))}, nil
	})}
	call := func(body Row, session, proof string, want int) Row {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "https://example.com/user/api/submissions", strings.NewReader(encode(body)))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "https://example.com")
		if session != "" {
			r.AddCookie(&http.Cookie{Name: "starindex_user", Value: session})
			r.Header.Set("X-CSRF-Token", proof)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("submission status = %d, want %d: %s", w.Code, want, w.Body)
		}
		return object(decode(w.Body.String())["data"])
	}
	submit := func(body Row, kind, link string) Row {
		t.Helper()
		result := call(body, token, csrf, http.StatusOK)
		if str(result["type"]) != kind || str(result["status"]) != "pending" || integer(result["id"]) <= 0 {
			t.Fatalf("incorrect response for %s: %#v", link, result)
		}
		row, err := catalogRecord(a.DB, "submissions", integer(result["id"]), false)
		if err != nil {
			t.Fatal(err)
		}
		if str(row["type"]) != kind || str(row["status"]) != "pending" || str(row["url"]) != link || integer(row["user_id"]) != user {
			t.Fatalf("incorrect stored submission: %#v", row)
		}
		return row
	}

	botInput := Row{
		"url": "@Fixture_Lookup_Bot", "type": "auto",
		"title": "自定义收录机器人", "description": "提交人编写的介绍", "category_id": category,
	}
	call(botInput, "", "", http.StatusUnauthorized)
	call(botInput, token, "", http.StatusForbidden)
	call(Row{"url": "https://example.com/not-telegram", "type": "auto"}, token, csrf, http.StatusUnprocessableEntity)
	if fetches != 0 {
		t.Fatalf("unauthorized/invalid requests triggered %d lookups", fetches)
	}
	bot := submit(botInput, "bot", botURL)
	if str(bot["title"]) != str(botInput["title"]) || str(bot["description"]) != str(botInput["description"]) || integer(bot["category_id"]) != category {
		t.Fatalf("automatic type detection overwrote editable metadata: %#v", bot)
	}
	call(Row{"url": botURL, "type": "auto"}, token, csrf, http.StatusConflict)
	if fetches != 1 {
		t.Fatalf("expected one preview request after duplicate; got %d", fetches)
	}
	video := submit(Row{"url": videoURL}, "video", videoURL)
	if str(video["title"]) != "公开视频标题" || str(video["description"]) != "公开视频标题" {
		t.Fatalf("a link-only submission did not use Telegram metadata: %#v", video)
	}
	submit(Row{"url": websiteURL, "title": "测试网站", "type": "website"}, "website", websiteURL)
	submit(Row{"url": manualURL, "title": "人工选择其他", "type": "other"}, "other", manualURL)
	if fetches != 2 {
		t.Fatalf("manually typed submissions should not fetch metadata, got %d requests", fetches)
	}
	published, err := a.catalogReview(Row{"status": "approved"}, integer(bot["id"]), 0)
	if err != nil {
		t.Fatal(err)
	}
	resource, err := catalogRecord(a.DB, "resources", integer(published["resource_id"]), false)
	if err != nil || str(resource["type"]) != "bot" || str(resource["status"]) != "published" {
		t.Fatalf("approval failed to preserve classified type: %v, %v", resource, err)
	}
	result := searchCatalogKeywords(t, a, Row{"q": bot["title"], "type": "bot"})
	assertCatalogKeywordResultIDs(t, result, integer(resource["id"]))
	if fetches != 2 {
		t.Fatalf("review and search should not fetch metadata, got %d requests", fetches)
	}
	call(botInput, token, csrf, http.StatusConflict)
	if fetches != 2 {
		t.Fatalf("already published resources should not fetch metadata, got %d requests", fetches)
	}

	call(Row{"url": unavailableURL, "type": "auto"}, token, csrf, http.StatusUnprocessableEntity)
	fallback := submit(Row{"url": unavailableURL, "type": "auto", "title": "人工填写的备用标题"}, "other", unavailableURL)
	if str(fallback["title"]) != "人工填写的备用标题" {
		t.Fatalf("the fallback should keep the submitted title: %#v", fallback)
	}
	// Six attempts have used the quota: bot, video, website, manual, and two
	// unavailable previews. Failed fetches must not permit unbounded retries.
	for range 4 {
		call(Row{"url": quotaUnavailableURL, "type": "auto"}, token, csrf, http.StatusUnprocessableEntity)
	}
	beforeLimit := fetches
	call(Row{"url": quotaUnavailableURL, "type": "auto"}, token, csrf, http.StatusTooManyRequests)
	if fetches != beforeLimit {
		t.Fatal("an over-quota submission contacted Telegram")
	}
}

func TestTelegramAddShowsDetectedTypeMySQL(t *testing.T) {
	a := newCatalogKeywordSearchFixture(t)
	const link = "https://t.me/fixture_receipt_bot"
	a.HTTP = &http.Client{Transport: commerceFixtureTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet || r.URL.String() != link {
			return nil, fmt.Errorf("unexpected preview request: %s %s", r.Method, r.URL)
		}
		const markup = `<div class="tgme_page_title">收录测试助手</div>
			<div class="tgme_page_action"><a class="tgme_action_button_new" href="tg://resolve?domain=fixture_receipt_bot">Start Bot</a></div>`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(markup))}, nil
	})}
	var receipt Row
	a.TelegramCall = func(_ context.Context, method string, params Row) (Row, error) {
		if method == "sendMessage" {
			receipt = params
			return Row{"message_id": 100}, nil
		}
		return nil, fmt.Errorf("unexpected Telegram method: %s", method)
	}
	const telegramUserID = int64(8023456789)
	message := Row{
		"message_id": 25, "text": "/add @Fixture_Receipt_Bot",
		"chat": Row{"id": telegramUserID, "type": "private"},
		"from": Row{"id": telegramUserID, "first_name": "Auto fixture"},
	}
	if err := a.handleUpdate(context.Background(), Row{"message": message}, Row{"id": int64(8023456790)}); err != nil {
		t.Fatal(err)
	}
	text := str(receipt["text"])
	for _, part := range []string{"收录测试助手", "类型：机器人", "待审核", "我的提交记录"} {
		if !strings.Contains(text, part) {
			t.Fatalf("receipt is missing %q: %s", part, text)
		}
	}
	if integer(object(receipt["reply_parameters"])["message_id"]) != 25 {
		t.Fatalf("public submission lost its reply context: %#v", receipt)
	}
	row, err := one(a.DB, "SELECT * FROM ts_submissions WHERE url_hash=?", hash(link))
	if err != nil || str(row["type"]) != "bot" || str(row["status"]) != "pending" {
		t.Fatalf("automatic bot submission classification was not stored: %v, %v", row, err)
	}
}
