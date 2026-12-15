package main

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/multica-ai/multica/server/internal/dbreader"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type review12822Starter struct {
	dbreader.TxStarter
	beforeRuntimeRead func()
}

func (s review12822Starter) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := s.TxStarter.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return review12822Tx{Tx: tx, beforeRuntimeRead: s.beforeRuntimeRead}, nil
}

type review12822Tx struct {
	pgx.Tx
	beforeRuntimeRead func()
}

func (tx review12822Tx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.HasPrefix(sql, "-- name: AnyAgentRuntimeOnline ") {
		tx.beforeRuntimeRead()
	}
	return tx.Tx.QueryRow(ctx, sql, args...)
}

// Commit a heartbeat status change after the work query has established its
// snapshot, but before the runtime query. Both answers must use that snapshot.
func TestReview12822RuntimeStatusSnapshot(t *testing.T) {
	if testPool == nil {
		t.Skip("database not available")
	}
	for _, initial := range []string{"online", "offline"} {
		t.Run(initial, func(t *testing.T) {
			fx := newTurnSettlementFixture(t)
			ctx := t.Context()
			if _, err := testPool.Exec(ctx, "UPDATE agent_runtime SET status = $1 WHERE id = $2", initial, fx.onlineRuntime); err != nil {
				t.Fatal(err)
			}
			issueID := fx.f.Issue(t, "active work snapshot")
			fx.f.Task(t, fx.workerA, testutil.Cols{"issue_id": issueID, "status": "queued", "runtime_id": fx.onlineRuntime})
			conn, err := pgx.ConnectConfig(ctx, testPool.Config().ConnConfig.Copy())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(context.Background())
			next := "online"
			if initial == "online" {
				next = "offline"
			}
			calls := 0
			starter := review12822Starter{TxStarter: conn, beforeRuntimeRead: func() {
				calls++
				// Use a different connection and commit before the second SELECT.
				if _, err := testPool.Exec(ctx, "UPDATE agent_runtime SET status = $1 WHERE id = $2", next, fx.onlineRuntime); err != nil {
					t.Fatal(err)
				}
			}}
			active, err := issueHasActiveWork(ctx, starter, db.IssueHasActiveWorkParams{IssueID: parseUUID(issueID)})
			if err != nil {
				t.Fatal(err)
			}
			if calls != 1 {
				t.Fatalf("runtime query hook calls = %d, want 1", calls)
			}
			var committed string
			if err := testPool.QueryRow(ctx, "SELECT status FROM agent_runtime WHERE id = $1", fx.onlineRuntime).Scan(&committed); err != nil {
				t.Fatal(err)
			}
			if committed != next {
				t.Fatalf("heartbeat did not commit: %q, want %q", committed, next)
			}
			if want := initial == "online"; active != want {
				t.Fatalf("active = %v after %s became %s, want snapshot answer %v", active, initial, next, want)
			}
		})
	}
}
