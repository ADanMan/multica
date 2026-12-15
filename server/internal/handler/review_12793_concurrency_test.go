package handler

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/multica-ai/multica/server/internal/testutil"
)

type review12793Starter struct {
	pool *pgxpool.Pool
	tag  string
}

func (s review12793Starter) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `SELECT set_config('application_name', $1, true)`, s.tag); err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return tx, nil
}

// Distinct legacy IDs can converge on one stable daemon ID through different
// provider runtime rows. The migration must preserve one binding per project.
func TestReview12793DifferentLegacyIDsConverge(t *testing.T) {
	if testHandler == nil {
		t.Fatal("database required")
	}
	for _, concurrent := range []bool{false, true} {
		t.Run(fmt.Sprintf("concurrent=%t", concurrent), func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stable := uuid.NewString()
			oldIDs := []string{"old-a-" + stable, "old-b-" + stable}
			providers := []string{"claude", "codex"}
			project := dbfx.Project(t, "Independent legacy convergence", testutil.Cols{"description": ""})
			oldRuntime := make([]string, 2)
			newRuntime := make([]string, 2)
			resources := make([]string, 2)
			for i := range 2 {
				oldRuntime[i] = dbfx.Runtime(t, fmt.Sprintf("old-%d-%s", i, stable), testutil.Cols{
					"daemon_id": oldIDs[i], "provider": providers[i], "runtime_mode": "local",
				})
				newRuntime[i] = dbfx.Runtime(t, fmt.Sprintf("new-%d-%s", i, stable), testutil.Cols{
					"daemon_id": stable, "provider": providers[i], "runtime_mode": "local",
				})
				resources[i] = dbfx.Insert(t, "project_resource", testutil.Cols{
					"project_id": project, "workspace_id": testWorkspaceID,
					"resource_type": "local_directory",
					"resource_ref":  testutil.Raw("'" + localDirectoryRefFixture(oldIDs[i], fmt.Sprintf("/srv/project-%d", i), fmt.Sprintf("directory-%d", i), "in_place") + "'::jsonb"),
					"label":         fmt.Sprintf("directory-%d", i), "position": i,
				})
			}
			tag := "review12793-" + stable
			merge := func(i int) error {
				h := &Handler{Queries: testHandler.Queries, TxStarter: review12793Starter{testPool, fmt.Sprintf("%s-%d", tag, i)}}
				return h.mergeLegacyRuntime(ctx, parseUUID(newRuntime[i]), parseUUID(oldRuntime[i]), oldIDs[i], providers[i], parseUUID(testUserID))
			}
			if !concurrent {
				for i := range 2 {
					if err := merge(i); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				holder, err := testPool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer holder.Rollback(ctx)
				if _, err := holder.Exec(ctx, `SELECT id FROM project_resource WHERE id = $1 FOR UPDATE`, resources[0]); err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 1)
				firstDone := done
				go func() { firstDone <- merge(0) }()
				var secondDone chan error
				defer func() {
					_ = holder.Rollback(ctx)
					cancel()
					// The normal path consumes done below. On failure, cancel
					// the transaction and drain it before fixture cleanup.
					if done != nil {
						<-done
					}
					if secondDone != nil {
						<-secondDone
					}
				}()
				ticker := time.NewTicker(10 * time.Millisecond)
				defer ticker.Stop()
				for {
					var blocked bool
					if err := testPool.QueryRow(ctx, `SELECT EXISTS (
                        SELECT 1 FROM pg_stat_activity WHERE application_name = $1
                        AND wait_event_type = 'Lock' AND query LIKE '%MigrateLocalDirectoryDaemonID%'
                    )`, tag+"-0").Scan(&blocked); err != nil {
						t.Fatal(err)
					}
					if blocked {
						break
					}
					select {
					case err := <-done:
						done = nil
						t.Fatalf("first merge finished before migration lock: %v", err)
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					case <-ticker.C:
					}
				}
				secondDone = make(chan error, 1)
				secondChannel := secondDone
				go func() { secondChannel <- merge(1) }()
				// Let the competing merge finish, or reach a serialization
				// lock, before releasing the fixture row. This also permits
				// implementations that serialize on a common project row.
				waiting := true
				for waiting {
					select {
					case err := <-secondDone:
						secondDone = nil
						if err != nil {
							t.Fatal(err)
						}
						waiting = false
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					case <-ticker.C:
						var blocked bool
						if err := testPool.QueryRow(ctx, `SELECT EXISTS (
                            SELECT 1 FROM pg_stat_activity WHERE application_name = $1
                            AND wait_event_type = 'Lock'
                        )`, tag+"-1").Scan(&blocked); err != nil {
							t.Fatal(err)
						}
						if blocked {
							waiting = false
						}
					}
				}
				if err := holder.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				firstErr := <-done
				done = nil
				if firstErr != nil {
					t.Fatal(firstErr)
				}
				if secondDone != nil {
					secondErr := <-secondDone
					secondDone = nil
					if secondErr != nil {
						t.Fatal(secondErr)
					}
				}
			}
			var count int
			if err := testPool.QueryRow(ctx, `SELECT count(*) FROM project_resource
                WHERE project_id = $1 AND resource_type = 'local_directory'
                AND resource_ref->>'daemon_id' = $2`, project, stable).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count != 1 {
				t.Fatalf("bindings for stable daemon = %d, want 1", count)
			}
			for i, id := range resources {
				var path string
				if err := testPool.QueryRow(ctx, `SELECT resource_ref->>'local_path' FROM project_resource WHERE id = $1`, id).Scan(&path); err != nil {
					t.Fatal(err)
				}
				if path != fmt.Sprintf("/srv/project-%d", i) {
					t.Fatalf("binding path changed: %q", path)
				}
			}
		})
	}
}
