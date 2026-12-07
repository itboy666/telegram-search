package app

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strings"
)

func (a *App) registerAdminResourceMetadataRefresh() {
	a.catalogAdmin("POST /admin/api/resources/{id}/refresh", "resources", "update", "result", true, func(r *http.Request, admin *Identity, body Row) (any, error) {
		if len(body) != 0 {
			return nil, catalogErr(422, "刷新资料仅使用资源已保存的链接，请勿传入额外字段。")
		}
		return a.refreshResourceMetadata(r.Context(), catalogID(r), admin)
	})
}

func (a *App) refreshResourceMetadata(ctx context.Context, id int64, admin *Identity) (Row, error) {
	access := admin.Access
	if !access.Has("resources.update") || !access.Has("resources.read") || !catalogReadable(access, "resources", "url") {
		return nil, catalogErr(403, "刷新资料需要资源查看、编辑和链接查看权限。")
	}
	var allowed []string
	for _, field := range []string{"title", "description", "members", "type", "tags"} {
		if catalogReadable(access, "resources", field) && catalogWritable(access, "resources", field) {
			allowed = append(allowed, field)
		}
	}
	if len(allowed) == 0 {
		return nil, catalogErr(403, "需要至少一项标题、简介、成员数、资源类型或关键词标签的编辑权限。")
	}
	snapshot, err := catalogRecord(a.DB, "resources", id, false)
	if err != nil {
		return nil, err
	}
	savedURL := str(snapshot["url"])
	link, err := NormalizeResourceURL(savedURL, "other")
	_, invite := telegramInviteURL(link)
	if err != nil || invite || str(snapshot["type"]) == "website" || link != savedURL {
		return nil, catalogErr(422, "仅支持刷新已保存的 Telegram 公开链接。")
	}
	if len(allowed) == 1 && allowed[0] == "type" && str(snapshot["type"]) != "other" {
		return Row{"updated": false}, nil
	}
	preview, err := a.fetchTelegramMetadata(ctx, link)
	if err != nil {
		return nil, err
	}

	return a.catalogTransaction(func(tx *sql.Tx) (Row, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		current, err := catalogRecord(tx, "resources", id, true)
		if err != nil {
			return nil, err
		}
		for _, field := range []string{"url", "url_hash", "type", "title", "description", "members", "tags", "updated_at"} {
			if str(current[field]) != str(snapshot[field]) {
				return nil, catalogErr(409, "资源在抓取期间已更新，请刷新列表后重试。")
			}
		}
		changes := Row{}
		for _, field := range allowed {
			switch field {
			case "title", "description":
				text := strings.TrimSpace(str(preview[field]))
				if text != "" && text != str(current[field]) && !(field == "title" && boolean(preview["title_fallback"])) {
					changes[field] = text
				}
			case "members":
				if n := integer(preview[field]); n > 0 && n != integer(current[field]) {
					changes[field] = n
				}
			case "type":
				// Only fill the unknown type; don't replace a concrete
				// type already assigned by an editor or an importer.
				kind := str(preview["type"])
				if str(current["type"]) == "other" && telegramDetectedType(kind) {
					changes[field] = kind
				}
			}
		}
		if catalogReadable(access, "resources", "tags") && catalogWritable(access, "resources", "tags") {
			merged := catalogMerge(current, changes)
			tags := catalogMetadataTags(str(merged["title"]), str(merged["description"]), str(current["tags"]))
			if tags != str(current["tags"]) {
				changes["tags"] = tags
			}
		}
		if len(changes) == 0 {
			return Row{"updated": false}, nil
		}
		changes["updated_at"] = now()
		if err = catalogUpdate(tx, "resources", id, changes); err != nil {
			return nil, err
		}
		if err = updateResourceSearchTerms(tx, id, catalogMerge(current, changes), true); err != nil {
			return nil, err
		}
		err = catalogAudit(tx, admin.ID, "刷新资源资料", fmt.Sprintf("资源 #%d", id))
		return Row{"updated": true}, err
	})
}
