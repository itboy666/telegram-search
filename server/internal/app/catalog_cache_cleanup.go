package app

import (
	"context"
	"errors"
	"time"
)

const (
	catalogCacheCleanupBatchSize = 2000
	catalogCacheCleanupMaxBatch  = 32
	catalogCacheCleanupBudget    = time.Second
)

// PurgeCatalogCache bounds housekeeping by both elapsed time and row count.
// Exhausting its own budget is an ordinary partial cleanup, so a backlog
// cannot stop the payment work that follows it. A caller cancellation still
// propagates. The count includes confirmed deletions; after cancellation MySQL
// can finish an in-flight delete, and repeating cleanup remains harmless.
// Live entries and business records are never deleted here.
func (a *App) PurgeCatalogCache(ctx context.Context) (int64, error) {
	return a.purgeCatalogEphemeral(ctx, "ts_catalog_cache")
}

// table is an internal constant, never a value from an HTTP request.
func (a *App) purgeCatalogEphemeral(ctx context.Context, table string) (int64, error) {
	if table != "ts_catalog_cache" && table != "ts_search_snapshots" {
		return 0, errors.New("invalid ephemeral catalog table")
	}
	cleanup, cancel := context.WithTimeout(ctx, catalogCacheCleanupBudget)
	defer cancel()
	var deleted int64
	cutoff := now()
	for batch := 0; batch < catalogCacheCleanupMaxBatch; batch++ {
		if err := ctx.Err(); err != nil {
			return deleted, err
		}
		if cleanup.Err() != nil {
			return deleted, nil
		}
		result, err := a.DB.ExecContext(cleanup, `DELETE FROM `+table+`
			WHERE expires_at<=? ORDER BY expires_at LIMIT ?`, cutoff, catalogCacheCleanupBatchSize)
		if err != nil {
			if catalogCacheTableMissing(err) {
				return deleted, nil // Pre-030 rolling deployment.
			}
			if callerErr := ctx.Err(); callerErr != nil {
				return deleted, callerErr
			}
			if errors.Is(err, context.DeadlineExceeded) || cleanup.Err() != nil {
				return deleted, nil
			}
			return deleted, err
		}
		count, err := result.RowsAffected()
		deleted += count
		if err != nil {
			return deleted, err
		}
		if count < catalogCacheCleanupBatchSize {
			break
		}
	}
	return deleted, nil
}
