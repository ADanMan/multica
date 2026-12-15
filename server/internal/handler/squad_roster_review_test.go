package handler

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/util"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// Roster faults affect only this fixture's squad or member. The counters
// distinguish an exercised fallback from a wrapper that never intercepted it.
type rosterReviewDB struct {
	db.DBTX
	squadID, missingAgent, missingUser, unknownMember      pgtype.UUID
	listFailure, skillsFailure                             bool
	listHits, agentHits, userHits, unknownHits, skillsHits int
}

func (f *rosterReviewDB) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.HasPrefix(sql, "-- name: ListSquadMembers ") && len(args) == 1 && args[0] == f.squadID {
		if f.listFailure {
			f.listHits++
			return nil, errors.New("synthetic roster failure; do not expose this detail")
		}
		rows, err := f.DBTX.Query(ctx, sql, args...)
		if err != nil || !f.unknownMember.Valid {
			return rows, err
		}
		return &rosterReviewRows{Rows: rows, owner: f}, nil
	}
	if f.skillsFailure && strings.HasPrefix(sql, "-- name: ListAgentSkillNamesByAgentIDs ") {
		f.skillsHits++
		return nil, errors.New("synthetic skill read failure")
	}
	return f.DBTX.Query(ctx, sql, args...)
}

func (f *rosterReviewDB) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if len(args) == 1 {
		if f.missingAgent.Valid && strings.HasPrefix(sql, "-- name: GetAgent ") && args[0] == f.missingAgent {
			f.agentHits++
			return rosterReviewErrorRow{}
		}
		if f.missingUser.Valid && strings.HasPrefix(sql, "-- name: GetUser ") && args[0] == f.missingUser {
			f.userHits++
			return rosterReviewErrorRow{}
		}
	}
	return f.DBTX.QueryRow(ctx, sql, args...)
}

type rosterReviewErrorRow struct{}

func (rosterReviewErrorRow) Scan(...any) error {
	return errors.New("synthetic member read failure; do not expose this detail")
}

type rosterReviewRows struct {
	pgx.Rows
	owner *rosterReviewDB
}

func (r *rosterReviewRows) Scan(dest ...any) error {
	if err := r.Rows.Scan(dest...); err != nil {
		return err
	}
	// Preserve the real row and model a future member type at the query
	// boundary without changing the database's shared enum/check constraints.
	if len(dest) == 6 && *dest[3].(*pgtype.UUID) == r.owner.unknownMember {
		*dest[2].(*string) = "future_member"
		r.owner.unknownHits++
	}
	return nil
}

func TestRosterReviewDistinguishesPartialAndUnavailable(t *testing.T) {
	if testHandler == nil {
		t.Fatal("PostgreSQL fixture is required for this review")
	}
	for _, seat := range []string{"leader", "member"} {
		for _, scenario := range []string{"empty", "unavailable", "agent-unreadable", "human-unreadable", "unsupported", "mixed", "skills-unavailable"} {
			t.Run(seat+"/"+scenario, func(t *testing.T) {
				ctx := t.Context()
				leaderID, _ := seededLeaderAgent(t)
				squad := seedSquadForBriefing(t, leaderID, "Synthetic roster review", "")
				selfID := createHandlerTestAgent(t, "Synthetic roster self", []byte("[]"))
				if seat == "member" {
					addAgentMember(t, squad.ID, selfID, "self role")
				}
				// A duplicate leader membership must never count as a skip.
				addAgentMember(t, squad.ID, leaderID, "leader role")
				fault := &rosterReviewDB{DBTX: testPool, squadID: squad.ID}
				var hidden []string
				addHidden := func(name string) string {
					id := createHandlerTestAgent(t, name, []byte("[]"))
					role := "hidden role " + name
					addAgentMember(t, squad.ID, id, role)
					hidden = append(hidden, name, id, role)
					return id
				}
				if scenario == "agent-unreadable" || scenario == "mixed" {
					fault.missingAgent = util.MustParseUUID(addHidden("Synthetic unreadable agent"))
				}
				if scenario == "human-unreadable" || scenario == "mixed" {
					_, userID, userName := seededHumanMember(t)
					addHumanMember(t, squad.ID, userID, "hidden human role")
					fault.missingUser = util.MustParseUUID(userID)
					hidden = append(hidden, userID, userName, "hidden human role")
				}
				if scenario == "unsupported" || scenario == "mixed" {
					fault.unknownMember = util.MustParseUUID(addHidden("Synthetic unsupported member"))
				}
				if scenario == "mixed" {
					archivedID := addHidden("Synthetic archived member")
					if _, err := testPool.Exec(ctx, `UPDATE agent SET archived_at = now(), archived_by = $1 WHERE id = $2`, testUserID, archivedID); err != nil {
						t.Fatal(err)
					}
				}
				var healthy string
				if scenario == "mixed" || scenario == "skills-unavailable" || scenario == "unavailable" {
					healthy = createHandlerTestAgent(t, "Synthetic visible colleague", []byte("[]"))
					addAgentMember(t, squad.ID, healthy, "visible role")
				}
				fault.listFailure = scenario == "unavailable"
				fault.skillsFailure = scenario == "skills-unavailable"
				queries := db.New(fault)
				self, err := testHandler.Queries.GetAgent(ctx, util.MustParseUUID(selfID))
				if err != nil {
					t.Fatal(err)
				}
				render := func(q *db.Queries) string {
					if seat == "leader" {
						return buildSquadLeaderBriefing(ctx, q, squad, true, leaderNoWorkflow, false)
					}
					return buildSquadMemberBriefing(ctx, q, squad, self)
				}
				out := render(queries)
				for _, secret := range append(hidden, "synthetic roster failure", "synthetic member read failure", "synthetic skill read failure") {
					if secret != "" && strings.Contains(out, secret) {
						t.Errorf("briefing exposes hidden identity or raw error %q", secret)
					}
				}
				emptyLine, unavailableLine := "Members: (none", "Members: (unavailable"
				if seat == "member" {
					emptyLine, unavailableLine = "Other members: (none)", "Other members: (unavailable"
				}
				if strings.Contains(out, emptyLine) != (scenario == "empty") {
					t.Errorf("empty-state classification is wrong for %s", scenario)
				}
				if strings.Contains(out, unavailableLine) != fault.listFailure {
					t.Errorf("unavailable-state classification is wrong for %s", scenario)
				}
				if healthy != "" {
					mention := "mention://agent/" + healthy
					if strings.Contains(out, mention) == fault.listFailure {
						t.Error("resolved colleague visibility does not match member-list availability")
					}
				}
				if fault.missingAgent.Valid && fault.agentHits != 1 || fault.missingUser.Valid && fault.userHits != 1 || fault.unknownMember.Valid && fault.unknownHits != 1 || fault.listFailure && fault.listHits != 1 || fault.skillsFailure && fault.skillsHits != 1 {
					t.Fatalf("fault boundary not exercised exactly once: agent=%d user=%d unknown=%d list=%d skills=%d", fault.agentHits, fault.userHits, fault.unknownHits, fault.listHits, fault.skillsHits)
				}
				if scenario == "mixed" || scenario == "agent-unreadable" || scenario == "human-unreadable" || scenario == "unsupported" {
					want := "Members not listed: "
					if seat == "member" {
						want = "1 squad member(s) could not be listed"
						if scenario == "mixed" {
							want = "4 squad member(s) could not be listed"
						}
					}
					if !strings.Contains(out, want) {
						t.Errorf("missing counted partial-roster diagnostic %q", want)
					}
					if seat == "leader" && scenario == "mixed" {
						for _, want := range []string{"1 archived", "2 could not be loaded this turn", "1 unsupported member type"} {
							if !strings.Contains(out, want) {
								t.Errorf("missing skip reason %q", want)
							}
						}
					}
				}
				if scenario == "skills-unavailable" && strings.Contains(out, "no skills assigned") {
					t.Error("failed skill lookup must not assert that skills are absent")
				}
				if scenario == "unavailable" {
					// A subsequent successful read uses current membership. No
					// unavailable result is retained in application state.
					refreshed := render(testHandler.Queries)
					if strings.Contains(refreshed, unavailableLine) || !strings.Contains(refreshed, "mention://agent/"+healthy) {
						t.Error("successful read did not restore the current colleague")
					}
				}
			})
		}
	}
}
