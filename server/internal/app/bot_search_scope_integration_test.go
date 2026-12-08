package app

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestBotTelegramSearchScopeMySQL(t *testing.T) {
	a := newCatalogKeywordSearchFixture(t)
	const keyword = "Telegram筛选夹具"
	community := seedCatalogKeywordResource(t, a, Row{"title": keyword + " 群组", "type": "group"}, true)
	article := seedCatalogKeywordResource(t, a, Row{"title": keyword + " 图文帖子", "type": "article", "url": "https://t.me/filter_fixture/11", "url_hash": hash("https://t.me/filter_fixture/11")}, true)
	website := seedCatalogKeywordResource(t, a, Row{"title": keyword + " 网站", "type": "website", "url": "https://example.com/filter/11", "url_hash": hash("https://example.com/filter/11")}, true)

	input := Row{"q": keyword, "page_size": 50}
	bot, err := a.Search(input, "bot")
	if err != nil || integer(bot["total"]) != 2 {
		t.Fatalf("Bot all should contain only the two Telegram resources: %v %v", bot, err)
	}
	seen := map[int64]bool{}
	for _, row := range rowsOf(bot["items"]) {
		seen[integer(row["id"])] = true
	}
	if !seen[community] || !seen[article] || seen[website] {
		t.Fatal("Bot all lost Telegram resources or retained a website")
	}
	post, err := a.Search(catalogMerge(input, Row{"type": botSearchPosts}), "bot")
	if err != nil || integer(post["total"]) != 1 || integer(rowsOf(post["items"])[0]["id"]) != article {
		t.Fatalf("posts must retain article resources: %v %v", post, err)
	}
	for _, kind := range []string{"website", "article"} {
		for _, source := range []string{"bot", "bot-page"} {
			if _, err := a.Search(catalogMerge(input, Row{"type": kind}), source); err == nil {
				t.Fatalf("removed Bot filter %q was accepted by %s", kind, source)
			}
		}
	}
	for _, source := range []string{"web", "api"} {
		full, err := a.Search(input, source)
		if err != nil || integer(full["total"]) != 3 {
			t.Fatalf("%s all must retain the full catalog: %v %v", source, full, err)
		}
		for _, kind := range []string{"website", "article"} {
			specific, err := a.Search(catalogMerge(input, Row{"type": kind}), source)
			if err != nil || integer(specific["total"]) != 1 {
				t.Fatalf("%s explicit %s filter changed: %v %v", source, kind, specific, err)
			}
		}
		if _, err := a.Search(catalogMerge(input, Row{"search_token": full["search_token"]}), "bot-page"); err == nil {
			t.Fatal("Bot accepted an all-types website/API snapshot")
		}
		if _, err := a.Search(catalogMerge(input, Row{"search_token": bot["search_token"]}), source); err == nil {
			t.Fatal("website/API accepted a Bot-only snapshot")
		}
	}
	page, err := a.Search(catalogMerge(input, Row{"search_token": bot["search_token"]}), "bot-page")
	if err != nil || str(page["search_token"]) != str(bot["search_token"]) || integer(page["total"]) != 2 {
		t.Fatalf("Bot pagination did not preserve its own scope: %v %v", page, err)
	}

	payload := decode(encode(a.renderSearch(Row{"id": randomHex(12), "query": keyword, "type": "", "chat_id": int64(-100123), "page": 1, "revision": 1}, bot)))
	keyboard := assertBotSearchFilterKeyboard(t, payload, "", "supergroup")
	if len(keyboard) != 2 {
		t.Fatalf("eight filter buttons should occupy two complete rows: %v", keyboard)
	}
	for _, row := range keyboard {
		for _, entry := range array(row) {
			button := object(entry)
			if str(button["text"]) == "网站" || str(button["text"]) == "图文" ||
				strings.HasSuffix(str(button["callback_data"]), ":twebsite") ||
				strings.HasSuffix(str(button["callback_data"]), ":tarticle") {
				t.Fatal("removed classification remains in the Bot keyboard")
			}
		}
	}
}

func TestBotRemovedFilterCallbacksExpireMySQL(t *testing.T) {
	a := newCatalogKeywordSearchFixture(t)
	const userID, messageID int64 = 9912301, 912
	calls := []Row{}
	a.TelegramCall = func(_ context.Context, method string, params Row) (Row, error) {
		if method != "answerCallbackQuery" {
			t.Fatalf("removed filter issued an unexpected Telegram call: %s", method)
		}
		calls = append(calls, params)
		return Row{"ok": true}, nil
	}
	for _, kind := range []string{"", "website", "article"} {
		session := randomHex(12)
		if _, err := a.DB.Exec(`INSERT INTO ts_bot_sessions
			(id,telegram_user_id,chat_id,message_id,query,type,page,revision,page_size,search_token,expires_at)
			VALUES(?,?,?,?,?,?,1,1,12,?,?)`,
			session, userID, userID, messageID, "旧分类搜索", kind, randomHex(24), future(time.Hour)); err != nil {
			t.Fatal(err)
		}
		actions := []string{"twebsite", "tarticle"}
		if kind != "" {
			actions = append(actions, "p2", "f1", "t")
		}
		for _, action := range actions {
			before, err := one(a.DB, "SELECT * FROM ts_bot_sessions WHERE id=?", session)
			if err != nil {
				t.Fatal(err)
			}
			calls = nil
			cb := Row{"id": "expired-filter", "data": "s:" + session + ":1:" + action,
				"from": Row{"id": userID}, "message": Row{"chat": Row{"id": userID, "type": "private"}, "message_id": messageID}}
			if err := a.botCallback(context.Background(), cb, 9001); err != nil {
				t.Fatal(err)
			}
			after, err := one(a.DB, "SELECT * FROM ts_bot_sessions WHERE id=?", session)
			if err != nil || encode(after) != encode(before) || len(calls) != 1 ||
				!boolean(calls[0]["show_alert"]) || !strings.Contains(str(calls[0]["text"]), "重新发送关键词") {
				t.Fatalf("legacy filter callback %s/%s changed results or omitted restart guidance: %v %v", kind, action, calls, err)
			}
		}
	}
}
