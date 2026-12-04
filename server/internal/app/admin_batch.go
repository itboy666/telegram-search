package app

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
)

const catalogBatchLimit = 50

func (a *App) handleResourceBatch(w http.ResponseWriter, r *http.Request, admin *Identity) {
	input, err := Body(r)
	if err != nil {
		catalogReply(w, nil, err)
		return
	}
	result, err := a.catalogResourceBatch(input, admin)
	catalogReply(w, result, err)
}

func (a *App) catalogResourceBatch(input Row, admin *Identity) (Row, error) {
	if err := catalogOnly(input, "action ids"); err != nil {
		return nil, err
	}
	action, _ := input["action"].(string)
	archive := action == "archive"
	if !archive && action != "delete" {
		return nil, catalogErr(422, "请选择有效的批量操作。")
	}
	if !admin.Access.Has("resources." + action) {
		return nil, catalogErr(403, "没有此操作的权限，请联系管理员。")
	}
	if archive {
		if err := admin.Access.CheckWrite("resources", Row{"status": "archived"}); err != nil {
			return nil, err
		}
	}
	ids, err := catalogBatchIDs(input["ids"], "资源", "资源")
	if err != nil {
		return nil, err
	}

	return a.catalogTransaction(func(tx *sql.Tx) (Row, error) {
		snapshots := make(map[int64]string, len(ids))
		if !archive {
			hashes := make([]string, 0, len(ids))
			for _, id := range ids {
				row, err := catalogRecord(tx, "resources", id, false)
				if err != nil {
					return nil, resourceBatchError(id, err)
				}
				snapshots[id] = str(row["url_hash"])
				hashes = append(hashes, snapshots[id])
			}
			// Match the existing lock order for resource writes: all URL
			// locks first, then resource rows in ascending ID order.
			if err := catalogLock(tx, hashes...); err != nil {
				return nil, err
			}
		}
		rows := make([]Row, 0, len(ids))
		for _, id := range ids {
			row, err := catalogRecord(tx, "resources", id, true)
			if err != nil {
				return nil, resourceBatchError(id, err)
			}
			if archive {
				if status := str(row["status"]); status == "blocked" || status == "invalid" {
					return nil, resourceBatchError(id, catalogErr(409, "封禁或失效资源不能批量归档，请先核实其状态。"))
				}
			} else if str(row["url_hash"]) != snapshots[id] {
				return nil, resourceBatchError(id, catalogErr(409, "记录已更新，请刷新后重试。"))
			}
			rows = append(rows, row)
		}
		for _, row := range rows {
			var err error
			if archive {
				err = catalogArchiveResource(tx, row, admin.ID)
			} else {
				err = catalogDeleteResource(tx, row, admin.ID)
			}
			if err != nil {
				return nil, resourceBatchError(integer(row["id"]), err)
			}
		}
		return Row{"count": len(ids)}, nil
	})
}

func resourceBatchError(id int64, err error) error {
	var domain *DomainError
	if errors.As(err, &domain) {
		return &DomainError{Status: domain.Status, Message: fmt.Sprintf("资源 #%d：%s", id, domain.Message), Fields: domain.Fields}
	}
	return err
}

func catalogBatchIDs(value any, itemName, idName string) ([]int64, error) {
	values, ok := value.([]any)
	if !ok || len(values) == 0 || len(values) > catalogBatchLimit {
		return nil, catalogErr(422, fmt.Sprintf("每次请选择 1 至 %d 条%s。", catalogBatchLimit, itemName))
	}
	ids := make([]int64, 0, len(values))
	seen := make(map[int64]bool, len(values))
	for _, value := range values {
		number, ok := value.(json.Number)
		if !ok {
			return nil, catalogErr(422, idName+" ID 必须是正整数。")
		}
		id, err := number.Int64()
		if err != nil || id < 1 {
			return nil, catalogErr(422, idName+" ID 必须是正整数。")
		}
		if seen[id] {
			return nil, catalogErr(422, idName+" ID 不可重复。")
		}
		seen[id] = true
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids, nil
}
