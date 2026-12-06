package app

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/html"
)

var telegramPageCount = regexp.MustCompile(`^([0-9]+|[0-9]{1,3}(?:,[0-9]{3})+|[0-9]{1,3}(?: [0-9]{3})+) (?:members?|subscribers?)(?:,|$)`)
var telegramPageStat = regexp.MustCompile(`^(?:[0-9]+(?:[,. ][0-9]+)*[kmb]?) (members?|subscribers?|monthly users?)(?:,|$)`)

func telegramDetectedType(kind string) bool {
	switch kind {
	case "bot", "group", "channel", "video", "audio", "file", "article":
		return true
	default:
		return false
	}
}

func telegramMetadataMembers(extra string) int64 {
	match := telegramPageCount.FindStringSubmatch(extra)
	if match == nil {
		return 0
	}
	count, err := strconv.ParseInt(strings.NewReplacer(",", "", " ", "").Replace(match[1]), 10, 64)
	if err != nil {
		return 0
	}
	return count
}

func telegramMetadataTitleFallback(title, path string) bool {
	title = strings.ToLower(strings.TrimSpace(title))
	switch title {
	case "", "telegram", "telegram contact", "telegram: join group chat", "telegram: join channel",
		strings.ToLower(path), "@" + strings.ToLower(path), "https://t.me/" + strings.ToLower(path), "t.me/" + strings.ToLower(path):
		return true
	}
	return strings.HasPrefix(title, "telegram: contact @") || strings.HasPrefix(title, "telegram: view @")
}

func nodeAttr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}
func nodeClass(n *html.Node, class string) bool {
	for _, s := range strings.Fields(nodeAttr(n, "class")) {
		if s == class {
			return true
		}
	}
	return false
}
func findNode(n *html.Node, predicate func(*html.Node) bool) *html.Node {
	if predicate(n) {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if found := findNode(c, predicate); found != nil {
			return found
		}
	}
	return nil
}
func classNode(n *html.Node, class string) *html.Node {
	if n == nil {
		return nil
	}
	return findNode(n, func(n *html.Node) bool { return nodeClass(n, class) })
}
func nodeText(n *html.Node) string {
	if n == nil {
		return ""
	}
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		if n.Data == "br" {
			b.WriteString(" ")
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return strings.Join(strings.Fields(b.String()), " ")
}

func telegramProfileKind(doc *html.Node, linkPath string, invite bool) (string, int64) {
	// The published page statistics are authoritative; don't infer bot
	// identity from the username ending, title, or user-written description.
	kind, members := "other", int64(0)
	findNode(doc, func(n *html.Node) bool {
		if !nodeClass(n, "tgme_page_extra") {
			return false
		}
		extra := strings.ToLower(nodeText(n))
		match := telegramPageStat.FindStringSubmatch(extra)
		if match == nil {
			return false
		}
		switch {
		case strings.HasPrefix(match[1], "member"):
			kind, members = "group", telegramMetadataMembers(extra)
		case strings.HasPrefix(match[1], "subscriber"):
			kind, members = "channel", telegramMetadataMembers(extra)
		case !invite && strings.HasPrefix(match[1], "monthly user"):
			// Monthly bot users aren't a group/channel member count.
			kind = "bot"
			return false
		default:
			return false
		}
		return true
	})
	if kind != "other" {
		return kind, members
	}

	action := classNode(doc, "tgme_page_action")
	if action == nil {
		return "other", 0
	}
	findNode(action, func(n *html.Node) bool {
		if n.Type != html.ElementNode || n.Data != "a" {
			return false
		}
		target, err := url.Parse(nodeAttr(n, "href"))
		if err != nil || target.Scheme != "tg" || target.User != nil {
			return false
		}
		label := strings.ToLower(nodeText(n))
		params := target.Query()
		if invite {
			if target.Host != "join" || params.Get("invite") != strings.TrimPrefix(linkPath, "+") {
				return false
			}
			switch label {
			case "join group", "join group chat":
				kind = "group"
			case "join channel":
				kind = "channel"
			}
		} else if target.Host == "resolve" && strings.EqualFold(params.Get("domain"), linkPath) &&
			(label == "start bot" || nodeClass(n, "tgme_action_bot")) {
			kind = "bot"
		}
		return kind != "other"
	})
	return kind, 0
}

func parseTelegramMetadata(body, link string) (Row, error) {
	doc, e := html.Parse(strings.NewReader(body))
	if e != nil {
		return nil, e
	}
	u, e := url.Parse(link)
	if e != nil {
		return nil, e
	}
	path := strings.Trim(u.Path, "/")
	title, desc, kind := "", "", "other"
	titleFallback := false
	unverifiedMedia := false
	var members int64
	bad := func() (Row, error) {
		return nil, &DomainError{Status: 422, Message: "无法获取该链接的公开标题，请确认链接有效且内容可公开访问。"}
	}
	_, invite := telegramInviteURL(link)
	if !invite && strings.Contains(path, "/") {
		n := findNode(doc, func(n *html.Node) bool {
			return nodeClass(n, "tgme_widget_message") && strings.EqualFold(nodeAttr(n, "data-post"), path)
		})
		if n == nil || classNode(n, "tgme_widget_message_error") != nil {
			return bad()
		}
		desc = nodeText(classNode(n, "tgme_widget_message_text"))
		unverifiedMedia = classNode(n, "message_media_not_supported") != nil ||
			classNode(n, "tgme_widget_message_media_not_supported") != nil
		switch {
		case classNode(n, "tgme_widget_message_video_player") != nil:
			kind = "video"
		case classNode(n, "tgme_widget_message_audio") != nil:
			kind = "audio"
		case classNode(n, "tgme_widget_message_document") != nil:
			kind = "file"
		case classNode(n, "tgme_widget_message_photo_wrap") != nil:
			kind = "article"
		case desc != "":
			kind = "article"
		default:
			return bad()
		}
		for _, class := range []string{"tgme_widget_message_document_title", "tgme_widget_message_audio_title", "tgme_widget_message_text", "tgme_widget_message_owner_name"} {
			if title = nodeText(classNode(n, class)); title != "" {
				titleFallback = class == "tgme_widget_message_owner_name"
				break
			}
		}
	} else {
		n := classNode(doc, "tgme_page_title")
		if n == nil {
			return bad()
		}
		title = nodeText(n)
		meta := findNode(doc, func(n *html.Node) bool { return n.Data == "meta" && nodeAttr(n, "property") == "og:title" })
		if meta != nil {
			ogTitle := nodeAttr(meta, "content")
			if ogTitle != "" && (telegramMetadataTitleFallback(title, path) || !telegramMetadataTitleFallback(ogTitle, path)) {
				title = ogTitle
			}
		}
		titleFallback = telegramMetadataTitleFallback(title, path)
		desc = nodeText(classNode(doc, "tgme_page_description"))
		kind, members = telegramProfileKind(doc, path, invite)
	}
	if strings.TrimSpace(title) == "" {
		return bad()
	}
	data := Row{"title": clip(title, 180), "description": clip(desc, 5000), "type": kind, "url": link}
	if titleFallback {
		data["title_fallback"] = true
	}
	if unverifiedMedia {
		data["unverified_media"] = true
	}
	if members > 0 {
		data["members"] = members
	}
	return data, nil
}
func (a *App) submitTelegram(ctx context.Context, userID int64, raw string) (Row, error) {
	return a.submitTelegramWithFields(ctx, userID, Row{"url": raw})
}

func (a *App) submitWebCatalog(ctx context.Context, userID int64, input Row) (Row, error) {
	switch kind := str(input["type"]); kind {
	case "", "auto":
		return a.submitTelegramWithFields(ctx, userID, input)
	default:
		if telegramDetectedType(kind) && str(a.Settings()[settingSubmissionsAutoApprove]) == "1" {
			if _, invite := telegramInviteURL(str(input["url"])); !invite {
				return a.submitTelegramWithFields(ctx, userID, input)
			}
		}
		return a.Submit(userID, input)
	}
}

func (a *App) submitTelegramWithFields(ctx context.Context, userID int64, input Row) (Row, error) {
	kind := str(input["type"])
	manual := kind != "" && kind != "auto"
	linkType := "other"
	if manual {
		linkType = kind
	}
	link, e := NormalizeResourceURL(str(input["url"]), linkType)
	if e != nil {
		return nil, e
	}
	title, e := catalogText(input["title"], 180, false)
	if e != nil {
		return nil, e
	}
	description, e := catalogText(input["description"], 5000, false)
	if e != nil {
		return nil, e
	}
	settings := a.Settings()
	if str(settings["submissions_enabled"]) != "1" {
		return nil, catalogErr(403, "暂未开放资源提交，请稍后再来。")
	}
	if manual && str(settings[settingSubmissionsAutoApprove]) != "1" {
		return a.Submit(userID, input)
	}
	u, e := one(a.DB, "SELECT * FROM ts_users WHERE id=?", userID)
	if e != nil {
		return nil, e
	}
	if u == nil || !boolean(u["status"]) {
		return nil, &DomainError{Status: 403, Message: "当前账号已停用。"}
	}
	if !boolean(u["submission_allowed"]) {
		return nil, &DomainError{Status: 403, Message: "你已被禁止提交收录。" + str(u["submission_note"])}
	}
	for _, table := range []string{"resources", "submissions"} {
		r, e := one(a.DB, "SELECT * FROM ts_"+table+" WHERE url_hash=?", hash(link))
		if e != nil {
			return nil, e
		}
		if r != nil {
			return nil, &DomainError{Status: 409, Message: catalogDuplicateMessage(r, table == "submissions")}
		}
	}
	// Claim the normal submission quota before any outgoing request.
	if e = a.limitCatalogSubmission(userID); e != nil {
		return nil, e
	}
	_, invite := telegramInviteURL(link)
	meta, e := a.fetchTelegramMetadata(ctx, link)
	eligible := e == nil && !invite &&
		telegramDetectedType(str(meta["type"])) && !boolean(meta["title_fallback"]) && !boolean(meta["unverified_media"]) &&
		(!manual || str(meta["type"]) == kind) &&
		(title == "" || title == str(meta["title"])) && (description == "" || description == str(meta["description"]))
	if e != nil {
		if ctx.Err() != nil {
			return nil, e
		}
		switch {
		case manual:
			return a.persistCatalogSubmission(userID, input, 0, false)
		case invite:
			meta = Row{"title": "Telegram 私人邀请", "type": "other", "url": link}
		case title != "":
			// The web form can provide a title even when Telegram can't
			// confirm the type. Allow an administrator to review it.
			meta = Row{"type": "other", "url": link}
		default:
			return nil, e
		}
	}
	if manual && !eligible {
		return a.persistCatalogSubmission(userID, input, 0, false)
	}
	if title != "" {
		meta["title"] = title
	}
	if description != "" {
		meta["description"] = description
	}
	meta["category_id"] = input["category_id"]
	return a.persistCatalogSubmission(userID, meta, 0, eligible)
}

func (a *App) fetchTelegramMetadata(ctx context.Context, link string) (Row, error) {
	preview := link
	if strings.Count(strings.TrimPrefix(link, "https://t.me"), "/") == 2 {
		preview += "?embed=1&mode=tme"
	}
	client := &http.Client{Timeout: 8 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	if a.HTTP != nil {
		client.Transport = a.HTTP.Transport
	}
	req, e := http.NewRequestWithContext(ctx, "GET", preview, nil)
	if e != nil {
		return nil, e
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 StarIndex/1.0")
	req.Header.Set("Accept-Language", "en")
	res, e := client.Do(req)
	if e != nil {
		return nil, &DomainError{Status: 503, Message: "暂时无法获取链接标题，请稍后重新发送。"}
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, &DomainError{Status: 422, Message: "链接没有可访问的公开页面。"}
	}
	b, e := io.ReadAll(io.LimitReader(res.Body, 2<<20))
	if e != nil {
		return nil, e
	}
	return parseTelegramMetadata(string(b), link)
}
