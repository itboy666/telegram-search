package app

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"testing"
	"time"
)

// An isolated SQL experiment, deliberately separate from the production
// deadline and cache. It changes no configured application data or settings.
func TestCatalogSearchPlanBenchmarkMySQL(t *testing.T) {
	if os.Getenv("STARINDEX_SEARCH_PLAN_BENCH") != "1" {
		t.Skip("set STARINDEX_SEARCH_PLAN_BENCH=1 and STARINDEX_INSTALL_TEST=1")
	}
	count := searchPerformanceEnvInt(t, "STARINDEX_SEARCH_PLAN_ROWS", 1_000_000, 1000, 2_000_000)
	a := newCatalogSearchScaleFixture(t, count)
	if os.Getenv("STARINDEX_SEARCH_PLAN_MEMORY") == "1" {
		catalogPlanMemoryComparison(t, a, count)
		return
	}
	for _, keyword := range []string{"中文资源", "资源"} {
		full, fullArgs, _ := searchCandidateStatement(keyword, "r.status='published'", nil, true)
		indexed, indexedArgs := catalogPlanIndexedOnly(t, full, fullArgs, keyword)
		from := strings.Index(indexed, "FROM ts_resources r ")
		if from < 0 {
			t.Fatal("production statement shape changed")
		}
		countSQL := "SELECT COUNT(*) " + indexed[from:]
		countArgs := indexedArgs[4:]
		primary := strings.Replace(indexed, "FROM ts_resources r ", "FROM ts_resources r FORCE INDEX(PRIMARY) ", 1)
		posting := strings.Replace(indexed,
			"FROM ts_resources r JOIN ts_resource_search_terms h0 ON h0.resource_id=r.id AND h0.term=CAST(? AS BINARY)",
			"FROM ts_resource_search_terms h0 STRAIGHT_JOIN ts_resources r ON r.id=h0.resource_id AND h0.term=CAST(? AS BINARY)", 1)
		primaryFrom := primary[strings.Index(primary, "FROM ts_resources r "):]
		postingFrom := posting[strings.Index(posting, "FROM ts_resource_search_terms h0 "):]
		expected := searchPerformanceExpectedCount(count, func(id int) bool { return id%10 != 0 })
		for _, variant := range []struct {
			name, rank, count string
			rankArgs, args    []any
			window            bool
		}{
			{"window_union_current", full, "", fullArgs, nil, true},
			{"window_indexed_only", indexed, "", indexedArgs, nil, true},
			{"split_union", full, "SELECT COUNT(*) FROM (" + full + ") c", fullArgs, fullArgs, false},
			{"split_direct_count", full, countSQL, fullArgs, countArgs, false},
			{"split_indexed_only", indexed, countSQL, indexedArgs, countArgs, false},
			{"window_primary", primary, "", indexedArgs, nil, true},
			{"split_primary", primary, "SELECT COUNT(*) " + primaryFrom, indexedArgs, countArgs, false},
			{"window_posting_driver", posting, "", indexedArgs, nil, true},
			{"split_posting_driver", posting, "SELECT COUNT(*) " + postingFrom, indexedArgs, countArgs, false},
		} {
			t.Run(keyword+"/"+variant.name, func(t *testing.T) {
				conn, err := a.DB.Conn(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Close()
				for repeat := 0; repeat < 2; repeat++ {
					ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
					start := time.Now()
					var total int64
					countDuration := time.Duration(0)
					if !variant.window {
						if err = conn.QueryRowContext(ctx, variant.count, variant.args...).Scan(&total); err != nil {
							cancel()
							t.Fatal(err)
						}
						countDuration = time.Since(start)
					}
					selectColumns := "m.id,m.relevance"
					if variant.window {
						selectColumns += ",COUNT(*) OVER()"
					}
					query := "SELECT " + selectColumns + " FROM (" + variant.rank + ") m ORDER BY m.relevance DESC,m.id DESC LIMIT 5000"
					candidates, err := catalogPlanReadRows(ctx, conn, query, variant.rankArgs, variant.window, &total)
					elapsed := time.Since(start)
					cancel()
					if err != nil || total != expected || candidates != min(count, 5000) && expected >= 5000 {
						t.Fatalf("count=%d expected=%d candidates=%d err=%v", total, expected, candidates, err)
					}
					t.Logf("keyword=%s variant=%s repeat=%d count=%d total=%s count_query=%s ranking=%s", keyword, variant.name, repeat+1, total,
						elapsed.Round(time.Millisecond), countDuration.Round(time.Millisecond), (elapsed - countDuration).Round(time.Millisecond))
				}
				var plan string
				if err := conn.QueryRowContext(context.Background(), "EXPLAIN FORMAT=TREE SELECT m.id,m.relevance FROM ("+variant.rank+") m ORDER BY m.relevance DESC,m.id DESC LIMIT 5000", variant.rankArgs...).Scan(&plan); err != nil {
					t.Fatal(err)
				}
				t.Logf("plan %s: %s", variant.name, plan)
			})
		}
	}
	catalogPlanMemoryComparison(t, a, count)
}

func catalogPlanMemoryComparison(t *testing.T, a *App, count int) {
	t.Helper()
	conn, err := a.DB.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	var original int64
	if err = conn.QueryRowContext(context.Background(), "SELECT @@session.tmp_table_size").Scan(&original); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := conn.ExecContext(context.Background(), "SET SESSION tmp_table_size=?", original); err != nil {
			t.Error("restore isolated benchmark session", err)
		}
	}()
	statement, args, _ := searchCandidateStatement("中文资源", "r.status='published'", nil, true)
	query := "SELECT m.id,m.relevance,COUNT(*) OVER() FROM (" + statement + ") m ORDER BY m.relevance DESC,m.id DESC LIMIT 5000"
	expected := searchPerformanceExpectedCount(count, func(id int) bool { return id%10 != 0 })
	for repeat, memory := range []int64{original, 64 << 20, original, 64 << 20} {
		if _, err := conn.ExecContext(context.Background(), "SET SESSION tmp_table_size=?", memory); err != nil {
			t.Fatal(err)
		}
		before := catalogPlanDiskTempTables(t, conn)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		started := time.Now()
		var total int64
		candidates, err := catalogPlanReadRows(ctx, conn, query, args, true, &total)
		elapsed := time.Since(started)
		cancel()
		if err != nil || total != expected || candidates != int(min(expected, 5000)) {
			t.Fatal("session memory experiment changed exact results", candidates, total, expected, err)
		}
		after := catalogPlanDiskTempTables(t, conn)
		t.Logf("session tmp_table_size=%d repeat=%d hot_total=%d elapsed=%s disk_temp_tables=%d",
			memory, repeat+1, total, elapsed.Round(time.Millisecond), after-before)
	}
}

func catalogPlanDiskTempTables(t *testing.T, conn *sql.Conn) int64 {
	t.Helper()
	var name, value string
	if err := conn.QueryRowContext(context.Background(), "SHOW SESSION STATUS LIKE 'Created_tmp_disk_tables'").Scan(&name, &value); err != nil {
		t.Fatal(err)
	}
	return integer(value)
}

func catalogPlanIndexedOnly(t *testing.T, statement string, args []any, keyword string) (string, []any) {
	t.Helper()
	parts := strings.SplitN(statement, "UNION ALL", 2)
	if len(parts) != 2 {
		t.Fatal("production statement no longer has indexed/legacy branches")
	}
	terms := 0
	for _, group := range catalogQuerySearchGroups(keyword) {
		terms += len(group)
	}
	return strings.TrimSpace(parts[0]), args[:4+terms]
}

func catalogPlanReadRows(ctx context.Context, conn *sql.Conn, statement string, args []any, window bool, total *int64) (int, error) {
	rows, err := conn.QueryContext(ctx, statement, args...)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var id int64
		var relevance int
		if window {
			err = rows.Scan(&id, &relevance, total)
		} else {
			err = rows.Scan(&id, &relevance)
		}
		if err != nil {
			return count, err
		}
		count++
	}
	return count, rows.Err()
}
