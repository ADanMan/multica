package handler

import (
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/multica-ai/multica/server/internal/testutil"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

type review12820Root struct {
	id, resolutionID, resolution string
	replies                      int32
	activity                     time.Time
}

func review12820Roots(t *testing.T, issueID string, limit int32, since *time.Time) []review12820Root {
	t.Helper()
	result := []review12820Root{}
	add := func(id pgtype.UUID, replies int32, activity pgtype.Timestamptz, resolutionID pgtype.UUID, resolution pgtype.Text) {
		r := review12820Root{id: uuidToString(id), replies: replies, activity: activity.Time.UTC()}
		if resolutionID.Valid {
			r.resolutionID, r.resolution = uuidToString(resolutionID), resolution.String
		}
		result = append(result, r)
	}
	q := db.New(testPool)
	if since == nil {
		rows, err := q.ListRootCommentsForIssue(t.Context(), db.ListRootCommentsForIssueParams{
			IssueID: parseUUID(issueID), WorkspaceID: parseUUID(testWorkspaceID), RowLimit: limit,
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			add(r.ID, r.ReplyCount, r.LastActivityAt, r.ResolutionID, r.ResolutionContent)
		}
	} else {
		rows, err := q.ListRootCommentsSinceForIssue(t.Context(), db.ListRootCommentsSinceForIssueParams{
			IssueID: parseUUID(issueID), WorkspaceID: parseUUID(testWorkspaceID), RowLimit: limit,
			Since: pgtype.Timestamptz{Time: *since, Valid: true},
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			add(r.ID, r.ReplyCount, r.LastActivityAt, r.ResolutionID, r.ResolutionContent)
		}
	}
	return result
}

func TestReview12820RootAndResolutionIDTies(t *testing.T) {
	if testPool == nil {
		t.Skip("database not available")
	}
	f := testutil.New(testPool, testWorkspaceID, testUserID)
	issueID := f.Issue(t, "root query timestamp ties")
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	roots := []string{uuid.NewString(), uuid.NewString()}
	replies := []string{uuid.NewString(), uuid.NewString()}
	sort.Strings(roots)
	sort.Strings(replies)
	// Insert larger UUIDs first so heap insertion order cannot satisfy the tie.
	for i := 1; i >= 0; i-- {
		f.Comment(t, issueID, "root", testutil.Cols{"id": roots[i], "created_at": base})
	}
	for i := 1; i >= 0; i-- {
		f.Comment(t, issueID, replies[i], testutil.Cols{
			"id": replies[i], "parent_id": roots[1], "created_at": base.Add(time.Minute),
			"resolved_at": base.Add(2 * time.Minute), "resolved_by_type": "member", "resolved_by_id": testUserID,
		})
	}
	low := review12820Root{id: roots[0], activity: base}
	high := review12820Root{id: roots[1], replies: 2, activity: base.Add(time.Minute), resolutionID: replies[0], resolution: replies[0]}
	before := base.Add(-time.Second)
	for _, tc := range []struct {
		name  string
		since *time.Time
		limit int32
		want  []review12820Root
	}{
		{"all newest one", nil, 1, []review12820Root{high}},
		{"all both", nil, 2, []review12820Root{low, high}},
		{"since oldest one", &before, 1, []review12820Root{low}},
		{"since both", &before, 2, []review12820Root{low, high}},
		{"since excludes equal timestamp", &base, 2, []review12820Root{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := review12820Roots(t, issueID, tc.limit, tc.since); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("rows = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestReview12820ForeignParentsPruneTheirSubtrees(t *testing.T) {
	if testPool == nil {
		t.Skip("database not available")
	}
	f := testutil.New(testPool, testWorkspaceID, testUserID)
	issueID := f.Issue(t, "root query ancestry boundaries")
	otherIssue := f.Issue(t, "other issue")
	otherWorkspace := createOtherTestWorkspace(t)
	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	root := f.Comment(t, issueID, "root", testutil.Cols{"created_at": base})
	valid := f.Comment(t, issueID, "valid resolution", testutil.Cols{
		"parent_id": root, "created_at": base.Add(time.Minute), "resolved_at": base.Add(2 * time.Minute), "resolved_by_type": "member", "resolved_by_id": testUserID,
	})
	for _, cols := range []testutil.Cols{
		{"issue_id": otherIssue},
		{"workspace_id": otherWorkspace},
	} {
		cols["parent_id"], cols["created_at"] = root, base.Add(20*time.Minute)
		bridge := f.Comment(t, issueID, "foreign parent", cols)
		// Returning to the requested issue/workspace below an excluded parent
		// must not make the descendant reachable from the selected root.
		f.Comment(t, issueID, "unreachable resolution", testutil.Cols{
			"parent_id": bridge, "created_at": base.Add(30 * time.Minute), "resolved_at": base.Add(40 * time.Minute), "resolved_by_type": "member", "resolved_by_id": testUserID,
		})
	}
	before := base.Add(-time.Second)
	want := []review12820Root{{id: root, replies: 1, activity: base.Add(time.Minute), resolutionID: valid, resolution: "valid resolution"}}
	for _, tc := range []struct {
		name  string
		since *time.Time
	}{{"all", nil}, {"since", &before}} {
		t.Run(tc.name, func(t *testing.T) {
			if got := review12820Roots(t, issueID, 100, tc.since); !reflect.DeepEqual(got, want) {
				t.Fatalf("rows = %+v, want %+v", got, want)
			}
		})
	}
}
