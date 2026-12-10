package app

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

func catalogTestVersion(t *testing.T, app *App) uint64 {
	t.Helper()
	var version uint64
	if err := app.DB.QueryRow("SELECT version FROM ts_catalog_versions WHERE id=1").Scan(&version); err != nil {
		t.Fatal(err)
	}
	return version
}

func assertCatalogVersionChange(t *testing.T, app *App, changed bool, operation func() error) {
	t.Helper()
	before := catalogTestVersion(t, app)
	if err := operation(); err != nil {
		t.Fatal(err)
	}
	after := catalogTestVersion(t, app)
	if changed && after <= before {
		t.Fatalf("catalog change did not invalidate cached candidates: version %d -> %d", before, after)
	}
	if !changed && after != before {
		t.Fatalf("unchanged catalog invalidated cache: version %d -> %d", before, after)
	}
}

func TestCatalogMutationInvalidationMySQL(t *testing.T) {
	app := newCatalogKeywordSearchFixture(t)
	var resourceID, categoryID int64

	assertCatalogVersionChange(t, app, true, func() error {
		row, err := app.catalogSaveResource(Row{
			"title": "缓存更新前", "url": "https://t.me/cache_mutation_fixture", "type": "group",
		}, 0, 0)
		resourceID = integer(row["id"])
		return err
	})
	assertCatalogVersionChange(t, app, true, func() error {
		_, err := app.catalogSaveResource(Row{"title": "缓存更新后"}, resourceID, 0)
		return err
	})
	assertCatalogVersionChange(t, app, false, func() error {
		return catalogUpdate(app.DB, "resources", resourceID, Row{"title": "缓存更新后"})
	})
	assertCatalogVersionChange(t, app, true, func() error {
		_, err := app.catalogTransaction(func(tx *sql.Tx) (Row, error) {
			row, err := catalogRecord(tx, "resources", resourceID, true)
			if err != nil {
				return nil, err
			}
			return nil, catalogArchiveResource(tx, row, 0)
		})
		return err
	})
	assertCatalogVersionChange(t, app, true, func() error {
		_, err := app.catalogDelete("resources", resourceID, 0)
		return err
	})
	assertCatalogVersionChange(t, app, true, func() error {
		row, err := app.catalogSaveCategory(Row{"name": "缓存分类"}, 0, 0)
		categoryID = integer(row["id"])
		return err
	})
	assertCatalogVersionChange(t, app, true, func() error {
		_, err := app.catalogSaveCategory(Row{"name": "缓存分类更新"}, categoryID, 0)
		return err
	})
	assertCatalogVersionChange(t, app, true, func() error {
		_, err := app.catalogDelete("categories", categoryID, 0)
		return err
	})
}

func TestCatalogInvalidationRollsBackWithMutationMySQL(t *testing.T) {
	app := newCatalogKeywordSearchFixture(t)
	id := seedCatalogKeywordResource(t, app, Row{"title": "事务原始标题"}, true)
	before := catalogTestVersion(t, app)
	cancelled := errors.New("reject the surrounding transaction")
	_, err := app.catalogTransaction(func(tx *sql.Tx) (Row, error) {
		if err := catalogUpdate(tx, "resources", id, Row{"title": "未提交的更新"}); err != nil {
			return nil, err
		}
		return nil, cancelled
	})
	if !errors.Is(err, cancelled) {
		t.Fatalf("rollback error = %v", err)
	}
	if after := catalogTestVersion(t, app); after != before {
		t.Fatalf("rolled-back mutation invalidated catalog: %d -> %d", before, after)
	}
	row, err := catalogRecord(app.DB, "resources", id, false)
	if err != nil || str(row["title"]) != "事务原始标题" {
		t.Fatalf("resource did not roll back: %#v, %v", row, err)
	}
}

func TestCatalogSubmissionInvalidationMySQL(t *testing.T) {
	app := newCatalogKeywordSearchFixture(t)
	userID, err := catalogInsert(app.DB, "users", Row{
		"username": "cache_submit_fixture", "display_name": "缓存测试", "password_hash": "",
		"status": 1, "submission_allowed": 1, "created_at": now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	var submissionID int64
	assertCatalogVersionChange(t, app, false, func() error {
		row, err := app.persistCatalogSubmission(userID, Row{
			"title": "待审核资源", "url": "https://t.me/cache_submission_fixture", "type": "channel",
		}, 0, false, 0)
		submissionID = integer(row["id"])
		return err
	})
	assertCatalogVersionChange(t, app, true, func() error {
		_, err := app.catalogReview(Row{"status": "approved"}, submissionID, 0)
		return err
	})
	assertCatalogVersionChange(t, app, false, func() error {
		row, err := app.persistCatalogSubmission(userID, Row{
			"title": "拒绝资源", "url": "https://t.me/cache_rejected_fixture", "type": "channel",
		}, 0, false, 0)
		submissionID = integer(row["id"])
		return err
	})
	assertCatalogVersionChange(t, app, false, func() error {
		_, err := app.catalogReview(Row{"status": "rejected", "review_note": "重复内容"}, submissionID, 0)
		return err
	})
}

func TestCatalogImportAndIndexInvalidationMySQL(t *testing.T) {
	app := newCatalogKeywordSearchFixture(t)
	ctx := context.Background()
	data, err := catalogValidateResource(app.DB, Row{
		"title": "批量导入缓存", "url": "https://t.me/cache_import_fixture", "type": "group",
	})
	if err != nil {
		t.Fatal(err)
	}
	for i, changed := range []bool{true, false} {
		t.Run([]string{"insert", "duplicate"}[i], func(t *testing.T) {
			assertCatalogVersionChange(t, app, changed, func() error {
				_, err := app.catalogTransaction(func(tx *sql.Tx) (Row, error) {
					return importBatch(ctx, tx, tx, []Row{data}, "cache_test", true)
				})
				return err
			})
		})
	}
	seedCatalogKeywordResource(t, app, Row{"title": "待补充索引"}, false)
	assertCatalogVersionChange(t, app, true, func() error {
		_, err := app.backfillResourceSearchBatch(ctx)
		return err
	})
	assertCatalogVersionChange(t, app, false, func() error {
		_, err := app.backfillResourceSearchBatch(ctx)
		return err
	})
	assertCatalogVersionChange(t, app, true, func() error {
		_, err := app.backfillResourceMetadataBatch(ctx)
		return err
	})
	assertCatalogVersionChange(t, app, false, func() error {
		_, err := app.backfillResourceMetadataBatch(ctx)
		return err
	})
}
