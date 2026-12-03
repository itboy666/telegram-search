package app

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
)

const submissionBatchLimit = 50

func (a *App) handleSubmissionBatch(w http.ResponseWriter, r *http.Request, admin *Identity) {
	input, err := Body(r)
	if err != nil {
		catalogReply(w, nil, err)
		return
	}
	result, err := a.catalogSubmissionBatch(input, admin)
	catalogReply(w, result, err)
}

func (a *App) catalogSubmissionBatch(input Row, admin *Identity) (Row, error) {
	action, _ := input["action"].(string)
	status := ""
	permission := "submissions.review"
	switch action {
	case "approve":
		status = "approved"
	case "reject":
		status = "rejected"
	case "delete":
		permission = "submissions.delete"
	default:
		return nil, catalogErr(422, "请选择有效的批量操作。")
	}
	if !admin.Access.Has(permission) {
		return nil, catalogErr(403, "没有此操作的权限，请联系管理员。")
	}

	var note any
	if action == "delete" {
		if err := catalogOnly(input, "action ids"); err != nil {
			return nil, err
		}
	} else {
		if err := catalogOnly(input, "action ids note"); err != nil {
			return nil, err
		}
		fields := Row{"status": status}
		value, supplied := input["note"]
		if action == "reject" || supplied {
			fields["review_note"] = value
		}
		if err := admin.Access.CheckWrite("submissions", fields); err != nil {
			return nil, err
		}
		if action == "reject" || supplied {
			text, err := catalogText(value, submissionReviewNoteLimit, action == "reject")
			if err != nil {
				return nil, err
			}
			note = text
		}
	}
	ids, err := submissionBatchIDs(input["ids"])
	if err != nil {
		return nil, err
	}

	return a.catalogTransaction(func(tx *sql.Tx) (Row, error) {
		hashes := make([]string, 0, len(ids))
		snapshots := make(map[int64]string, len(ids))
		for _, id := range ids {
			row, err := catalogRecord(tx, "submissions", id, false)
			if err != nil {
				return nil, err
			}
			hashes = append(hashes, str(row["url_hash"]))
			snapshots[id] = str(row["url_hash"])
		}
		// Acquire all URL locks before row locks, in the same order used by
		// other catalog writes. Overlapping batches also lock rows by ID.
		if err := catalogLock(tx, hashes...); err != nil {
			return nil, err
		}
		for _, id := range ids {
			row, err := catalogRecord(tx, "submissions", id, true)
			if err != nil {
				return nil, err
			}
			if str(row["url_hash"]) != snapshots[id] {
				return nil, catalogErr(409, "有申请已被更新，请刷新列表后重新选择。")
			}
			if action == "delete" {
				err = catalogDeleteSubmission(tx, row, admin.ID)
			} else {
				err = catalogReviewSubmission(tx, row, status, note, admin.ID)
			}
			if err != nil {
				return nil, err
			}
		}
		return Row{"count": len(ids)}, nil
	})
}

func submissionBatchIDs(value any) ([]int64, error) {
	values, ok := value.([]any)
	if !ok || len(values) == 0 || len(values) > submissionBatchLimit {
		return nil, catalogErr(422, "每次请选择 1 至 50 条收录申请。")
	}
	ids := make([]int64, 0, len(values))
	seen := make(map[int64]bool, len(values))
	for _, value := range values {
		number, ok := value.(json.Number)
		if !ok {
			return nil, catalogErr(422, "申请 ID 必须是正整数。")
		}
		id, err := number.Int64()
		if err != nil || id < 1 {
			return nil, catalogErr(422, "申请 ID 必须是正整数。")
		}
		if seen[id] {
			return nil, catalogErr(422, "申请 ID 不可重复。")
		}
		seen[id] = true
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids, nil
}
