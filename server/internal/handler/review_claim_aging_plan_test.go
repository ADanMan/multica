package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/multica-ai/multica/server/internal/testutil"
)

// This review probe compares the exact generated claim statement with its
// previous ordering. Every measured update is rolled back before the next run.
func TestReviewClaimAgingPlan(t *testing.T) {
	source, err := os.ReadFile("../../pkg/db/generated/agent.sql.go")
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile("(?s)const claimAgentTask = `(.+?)`").FindSubmatch(source)
	if len(match) != 2 {
		t.Fatal("claim statement not found")
	}
	aged := string(match[1])
	expression := "(atq.priority + $5::float8\n                 * (EXTRACT(EPOCH FROM now() - atq.created_at)::float8 / 3600.0)) DESC,\n             atq.created_at ASC, atq.id ASC"
	if strings.Count(aged, expression) != 1 {
		t.Fatal("unexpected claim ordering")
	}
	strict := strings.Replace(aged, expression, "atq.priority DESC, atq.created_at ASC, atq.id ASC", 1)
	for _, size := range []int{100, 1000, 10000} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			ctx := t.Context()
			rid := dbfx.Runtime(t, "aging plan runtime")
			aid := dbfx.Agent(t, "aging plan agent", rid, testutil.Cols{"max_concurrent_tasks": 1})
			dbfx.Cleanup(t, "DELETE FROM agent_task_queue WHERE agent_id=$1", aid)
			_, err := testPool.Exec(ctx, `INSERT INTO agent_task_queue(agent_id,runtime_id,status,priority,created_at)
    SELECT $1,$2,'queued',n%5,now()-n*interval '1 second' FROM generate_series(1,$3::integer) n`, aid, rid, size)
			if err != nil {
				t.Fatal(err)
			}
			// This isolated review database contains only synthetic fixture rows.
			if _, err := testPool.Exec(ctx, "ANALYZE agent_task_queue"); err != nil {
				t.Fatal(err)
			}
			for repeat := range 5 {
				for _, mode := range []string{"strict", "aging-zero", "aging-one"} {
					tx, err := testPool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					query := aged
					args := []any{60.0, parseUUID(aid), parseUUID(rid), 120.0}
					if mode == "strict" {
						query = strict
					} else if mode == "aging-zero" {
						args = append(args, 0.0)
					} else {
						args = append(args, 1.0)
					}
					var plan json.RawMessage
					err = tx.QueryRow(ctx, "EXPLAIN (ANALYZE,BUFFERS,FORMAT JSON,TIMING OFF) "+query, args...).Scan(&plan)
					rollbackErr := tx.Rollback(context.Background())
					if err != nil {
						t.Fatal(err)
					}
					if rollbackErr != nil {
						t.Fatal(rollbackErr)
					}
					t.Logf("PLAN size=%d mode=%s repeat=%d %s", size, mode, repeat, plan)
				}
			}
		})
	}
}
