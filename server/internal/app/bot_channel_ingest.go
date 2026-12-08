package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

const botChannelResourceSource = "telegram_channel"

var botChannelNoticePattern = regexp.MustCompile(`^该帖子已收录，消息将在[1-5]秒后自动删除！$`)
var botChannelAlbumPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,94}$`)

// Only the explicitly enabled public channels are ingestion sources. In
// particular, receiving a private channel update does not make its contents
// eligible for the public search index.
func (a *App) handleChannelPost(ctx context.Context, m Row, botID, updateID int64, edited bool) error {
	chat := object(m["chat"])
	chatID, messageID := integer(chat["id"]), integer(m["message_id"])
	username := strings.ToLower(strings.TrimSpace(str(chat["username"])))
	if botID <= 0 || updateID <= 0 || chatID >= 0 || messageID <= 0 ||
		str(chat["type"]) != "channel" || !userNamePattern.MatchString(username) ||
		integer(object(m["from"])["id"]) == botID || integer(object(m["via_bot"])["id"]) == botID ||
		botChannelServiceNotice(str(m["text"])) {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	content := botChannelPostContent(m)
	if content == nil {
		return nil // Ignore service messages and unsupported empty messages.
	}
	ready, err := a.channelIngestionPermissions(ctx, botID, chat)
	if err != nil || !ready {
		return err
	}
	key := fmt.Sprintf("message:%d", messageID)
	album := str(m["media_group_id"])
	if album != "" {
		if !botChannelAlbumPattern.MatchString(album) {
			return nil
		}
		key = "album:" + album
	}

	_, err = a.catalogTransaction(func(tx *sql.Tx) (Row, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// This lock serializes album fragments and also makes disabling a
		// source take effect before any subsequent ingestion transaction.
		channel, err := one(tx, "SELECT enabled,ingestion_ready FROM ts_bot_channels WHERE bot_id=? AND chat_id=? FOR UPDATE", botID, chatID)
		if err != nil || channel == nil || !boolean(channel["enabled"]) || !boolean(channel["ingestion_ready"]) {
			return nil, err
		}
		notice, err := one(tx, "SELECT id FROM ts_bot_channel_posts WHERE bot_id=? AND chat_id=? AND notice_message_id=? LIMIT 1", botID, chatID, messageID)
		if err != nil || notice != nil {
			return nil, err
		}
		post, err := one(tx, "SELECT * FROM ts_bot_channel_posts WHERE bot_id=? AND chat_id=? AND post_key=? FOR UPDATE", botID, chatID, key)
		if err != nil {
			return nil, err
		}
		if post == nil && edited {
			return nil, nil // An edit is not authorization to import old history.
		}
		editDate := max(int64(0), integer(m["edit_date"]))
		if post != nil && (integer(post["last_update_id"]) >= updateID ||
			(edited && editDate > 0 && editDate < integer(post["last_edit_date"]))) {
			return nil, nil
		}
		if _, err = tx.Exec("UPDATE ts_bot_channels SET username=?,title=?,updated_at=? WHERE bot_id=? AND chat_id=?",
			username, clip(str(chat["title"]), 255), now(), botID, chatID); err != nil {
			return nil, err
		}

		originalMessageID := messageID
		if post != nil {
			originalMessageID = integer(post["message_id"])
		}
		link, err := NormalizeResourceURL(fmt.Sprintf("https://t.me/%s/%d", username, originalMessageID), str(content["type"]))
		if err != nil {
			// A malformed Telegram identity must never stall the polling worker.
			var de *DomainError
			if errors.As(err, &de) {
				return nil, nil
			}
			return nil, err
		}
		values := catalogMerge(content, Row{"url": link, "status": "published"})
		if post == nil {
			return a.insertChannelPost(tx, values, botID, chatID, originalMessageID, updateID, editDate, key, album != "")
		}
		return a.updateChannelPost(tx, post, values, updateID, editDate, album != "", edited)
	})
	return err
}

func botChannelServiceNotice(text string) bool {
	text = strings.TrimSpace(text)
	return botChannelNoticePattern.MatchString(text) ||
		strings.HasPrefix(text, botChatUpdateNoticePrefix) ||
		strings.HasPrefix(text, channelRightsReadyNotice) ||
		strings.HasPrefix(text, channelRightsMissingNotice)
}

// Telegram already supplies authoritative media fields. No external page fetch
// is needed, and a content-only update never enters the ordinary search flow.
func botChannelPostContent(m Row) Row {
	kind := ""
	switch {
	case m["video"] != nil || m["animation"] != nil || m["video_note"] != nil:
		kind = "video"
	case m["audio"] != nil || m["voice"] != nil:
		kind = "audio"
	case m["document"] != nil:
		kind = "file"
	case m["photo"] != nil:
		kind = "article"
	case strings.TrimSpace(str(m["text"])) != "":
		kind = "article"
	default:
		return nil
	}
	description := strings.TrimSpace(str(m["text"]))
	if description == "" {
		description = strings.TrimSpace(str(m["caption"]))
	}
	title := strings.Join(strings.Fields(description), " ")
	if title == "" {
		title = strings.TrimSpace(str(object(m["chat"])["title"]))
		if title == "" {
			title = "频道"
		}
		title += " · " + str(ResourceTypes[kind])
	}
	return Row{"title": clip(title, 180), "description": clip(description, 5000), "type": kind}
}

func botChannelContentHash(data Row) string {
	return hash(encode(Row{"title": data["title"], "description": data["description"], "type": data["type"], "url": data["url"]}))
}

func (a *App) insertChannelPost(tx *sql.Tx, input Row, botID, chatID, messageID, updateID, editDate int64, key string, album bool) (Row, error) {
	if err := catalogLock(tx, hash(str(input["url"]))); err != nil {
		return nil, err
	}
	data, err := catalogValidateResource(tx, input)
	if err != nil {
		return nil, err
	}
	due := time.Now().UnixMilli()
	if album {
		due += 1500
	}
	tracking := Row{
		"bot_id": botID, "chat_id": chatID, "message_id": messageID, "post_key": key,
		"last_update_id": updateID, "last_edit_date": editDate, "content_hash": botChannelContentHash(data),
		"notice_state": "pending", "next_attempt_at": due, "last_error": "",
		"created_at": now(), "updated_at": now(),
	}
	// All existing link decisions, including pending and rejected submissions,
	// win over automatic channel ingestion. Do not silently approve them.
	if err = catalogAvailable(tx, str(data["url_hash"]), 0, 0); err != nil {
		var de *DomainError
		if !errors.As(err, &de) {
			return nil, err
		}
		tracking["notice_state"], tracking["next_attempt_at"], tracking["last_error"] = "skipped", int64(0), clip(de.Message, 500)
		_, err = catalogInsert(tx, "bot_channel_posts", tracking)
		return tracking, err
	}
	data["source"], data["created_at"] = botChannelResourceSource, now()
	resourceID, err := catalogInsert(tx, "resources", data)
	if err != nil {
		return nil, err
	}
	if err = updateResourceSearchTerms(tx, resourceID, data, false); err != nil {
		return nil, err
	}
	tracking["resource_id"] = resourceID
	if _, err = catalogInsert(tx, "bot_channel_posts", tracking); err != nil {
		return nil, err
	}
	if err = catalogAudit(tx, 0, "频道自动收录", fmt.Sprintf("资源 #%d · 频道 %d · 帖子 %d", resourceID, chatID, messageID)); err != nil {
		return nil, err
	}
	return tracking, nil
}

func (a *App) updateChannelPost(tx *sql.Tx, post, input Row, updateID, editDate int64, album, edited bool) (Row, error) {
	tracking := Row{"last_update_id": updateID, "last_edit_date": max(editDate, integer(post["last_edit_date"])), "updated_at": now()}
	resourceID := integer(post["resource_id"])
	if resourceID <= 0 {
		return tracking, catalogUpdate(tx, "bot_channel_posts", integer(post["id"]), tracking)
	}
	old, err := one(tx, "SELECT * FROM ts_resources WHERE id=?", resourceID)
	if err != nil {
		return nil, err
	}
	if old == nil || str(old["source"]) != botChannelResourceSource || str(old["status"]) != "published" {
		// A deleted or moderated resource remains deleted/moderated, even when
		// Telegram replays the original update or the channel edits its text.
		return tracking, catalogUpdate(tx, "bot_channel_posts", integer(post["id"]), tracking)
	}
	if err = catalogLock(tx, str(old["url_hash"]), hash(str(input["url"]))); err != nil {
		return nil, err
	}
	current, err := one(tx, "SELECT * FROM ts_resources WHERE id=? FOR UPDATE", resourceID)
	if err != nil {
		return nil, err
	}
	if current == nil || str(current["source"]) != botChannelResourceSource || str(current["status"]) != "published" {
		return tracking, catalogUpdate(tx, "bot_channel_posts", integer(post["id"]), tracking)
	}
	if str(current["url_hash"]) != str(old["url_hash"]) {
		return nil, catalogErr(409, "资源已更新，请稍后重试。")
	}
	if album && (!edited || str(input["description"]) == "") && str(current["description"]) != "" {
		// Later album fragments usually have no caption. Preserve the first
		// real caption instead of replacing it with a media fallback title.
		input = catalogMerge(input, Row{"title": current["title"], "description": current["description"]})
	}
	if album && !edited {
		// A mixed album retains its most specific media type as fragments arrive.
		rank := map[string]int{"article": 1, "file": 2, "audio": 3, "video": 4}
		if rank[str(current["type"])] > rank[str(input["type"])] {
			input["type"] = current["type"]
		}
	}
	input = catalogMerge(input, Row{"tags": current["tags"]})
	data, err := catalogValidateResource(tx, input)
	if err != nil {
		return nil, err
	}
	if err = catalogAvailable(tx, str(data["url_hash"]), resourceID, 0); err != nil {
		var de *DomainError
		if !errors.As(err, &de) {
			return nil, err
		}
		return tracking, catalogUpdate(tx, "bot_channel_posts", integer(post["id"]), tracking)
	}
	digest := botChannelContentHash(data)
	if digest != str(post["content_hash"]) || str(data["tags"]) != str(current["tags"]) {
		changes := Row{}
		for _, field := range []string{"title", "description", "type", "url", "url_hash", "tags", "updated_at"} {
			changes[field] = data[field]
		}
		if err = catalogUpdate(tx, "resources", resourceID, changes); err != nil {
			return nil, err
		}
		// Preserve manual labels while enriching metadata from Telegram.
		if err = updateResourceSearchTerms(tx, resourceID, catalogMerge(current, changes), true); err != nil {
			return nil, err
		}
	}
	tracking["content_hash"] = digest
	// Never reset notice_state: editing a post or receiving another album
	// fragment must not send another receipt or interrupt a scheduled deletion.
	return tracking, catalogUpdate(tx, "bot_channel_posts", integer(post["id"]), tracking)
}
