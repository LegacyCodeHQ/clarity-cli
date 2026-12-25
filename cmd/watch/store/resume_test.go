package store

import (
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOpenOrResumeSession_NoOpenSession_BehavesLikeOpenSession(t *testing.T) {
	db := openMigratedTestDB(t)
	seedWorktree(t, db, "main")
	runID := seedRun(t, db)

	opened, err := OpenOrResumeSession(db, "main", "digraph{a}", runID)
	require.NoError(t, err)

	assert.False(t, opened.Resumed)
	assert.False(t, opened.ClosedStale)
	assert.Zero(t, opened.NextPosition)

	var number int
	var closedAt sql.NullTime
	require.NoError(t, db.QueryRow(`SELECT number, closed_at FROM sessions WHERE id = ?`, opened.SessionID).Scan(&number, &closedAt))
	assert.Equal(t, 1, number)
	assert.False(t, closedAt.Valid)
}

func TestOpenOrResumeSession_OrphanWithMatchingSource_Resumes(t *testing.T) {
	db := openMigratedTestDB(t)
	seedWorktree(t, db, "main")
	runID := seedRun(t, db)

	// Simulate a prior process run: opened a session, wrote two snapshots,
	// then crashed before ever closing it.
	orphanID, err := OpenSession(db, "main", runID)
	require.NoError(t, err)
	require.NoError(t, AppendSnapshot(db, orphanID, 0, "digraph{a}", "dot", "baseline", time.Now().UTC()))
	require.NoError(t, AppendSnapshot(db, orphanID, 1, "digraph{a;b}", "dot", "incremental", time.Now().UTC()))

	opened, err := OpenOrResumeSession(db, "main", "digraph{a;b}", runID)
	require.NoError(t, err)

	assert.True(t, opened.Resumed, "identical rebuilt graph must resume the orphaned session")
	assert.False(t, opened.ClosedStale)
	assert.Equal(t, orphanID, opened.SessionID)
	assert.Equal(t, 2, opened.NextPosition, "next position must continue after the orphan's last one, not restart at 0")

	var closedAt sql.NullTime
	require.NoError(t, db.QueryRow(`SELECT closed_at FROM sessions WHERE id = ?`, orphanID).Scan(&closedAt))
	assert.False(t, closedAt.Valid, "a resumed session must not be closed")

	var sessionCount int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM sessions WHERE worktree_id = 'main'`).Scan(&sessionCount))
	assert.Equal(t, 1, sessionCount, "resuming must not create a second session")
}

func TestOpenOrResumeSession_OrphanWithDifferentSource_ClosesStaleAndOpensNew(t *testing.T) {
	db := openMigratedTestDB(t)
	seedWorktree(t, db, "main")
	runID := seedRun(t, db)

	orphanID, err := OpenSession(db, "main", runID)
	require.NoError(t, err)
	require.NoError(t, AppendSnapshot(db, orphanID, 0, "digraph{a}", "dot", "baseline", time.Now().UTC()))

	opened, err := OpenOrResumeSession(db, "main", "digraph{a;b;c}", runID)
	require.NoError(t, err)

	assert.False(t, opened.Resumed)
	assert.True(t, opened.ClosedStale)
	assert.Zero(t, opened.NextPosition)
	assert.NotEqual(t, orphanID, opened.SessionID, "a mismatched orphan must not be resumed")

	var orphanClosedAt sql.NullTime
	var orphanReason string
	require.NoError(t, db.QueryRow(
		`SELECT closed_at, closed_reason FROM sessions WHERE id = ?`, orphanID,
	).Scan(&orphanClosedAt, &orphanReason))
	assert.True(t, orphanClosedAt.Valid)
	assert.Equal(t, "stale", orphanReason)

	var newNumber int
	require.NoError(t, db.QueryRow(`SELECT number FROM sessions WHERE id = ?`, opened.SessionID).Scan(&newNumber))
	assert.Equal(t, 2, newNumber, "the fresh session must still be numbered after the closed orphan")
}

func TestOpenOrResumeSession_OrphanWithNoSnapshots_ClosesStaleAndOpensNew(t *testing.T) {
	db := openMigratedTestDB(t)
	seedWorktree(t, db, "main")
	runID := seedRun(t, db)

	// A session that exists but never got a single snapshot written — as
	// if the process crashed between OpenSession and the first
	// AppendSnapshot. Nothing to compare against, so it can't be resumed.
	orphanID, err := OpenSession(db, "main", runID)
	require.NoError(t, err)

	opened, err := OpenOrResumeSession(db, "main", "digraph{a}", runID)
	require.NoError(t, err)

	assert.False(t, opened.Resumed)
	assert.True(t, opened.ClosedStale)
	assert.NotEqual(t, orphanID, opened.SessionID)

	var orphanReason string
	require.NoError(t, db.QueryRow(`SELECT closed_reason FROM sessions WHERE id = ?`, orphanID).Scan(&orphanReason))
	assert.Equal(t, "stale", orphanReason)
}

func TestOpenOrResumeSession_OnlyLatestOpenSessionIsCandidate(t *testing.T) {
	db := openMigratedTestDB(t)
	seedWorktree(t, db, "main")
	runID := seedRun(t, db)

	// A pre-existing anomaly: an older open session that isn't the most
	// recent one for this worktree (shouldn't normally happen, but the
	// function must not get confused by it).
	older, err := OpenSession(db, "main", runID)
	require.NoError(t, err)
	require.NoError(t, AppendSnapshot(db, older, 0, "digraph{old}", "dot", "baseline", time.Now().UTC()))

	latest, err := OpenSession(db, "main", runID)
	require.NoError(t, err)
	require.NoError(t, AppendSnapshot(db, latest, 0, "digraph{new}", "dot", "baseline", time.Now().UTC()))

	opened, err := OpenOrResumeSession(db, "main", "digraph{new}", runID)
	require.NoError(t, err)

	assert.True(t, opened.Resumed)
	assert.Equal(t, latest, opened.SessionID, "only the highest-numbered open session is a resume candidate")

	// The older, un-considered orphan is left exactly as it was.
	var olderClosedAt sql.NullTime
	require.NoError(t, db.QueryRow(`SELECT closed_at FROM sessions WHERE id = ?`, older).Scan(&olderClosedAt))
	assert.False(t, olderClosedAt.Valid)
}
