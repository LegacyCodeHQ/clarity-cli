package watch

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LegacyCodeHQ/clarity/cmd/watch/protocol"
	"github.com/LegacyCodeHQ/clarity/cmd/watch/store"
	"github.com/LegacyCodeHQ/clarity/vcs"
	"github.com/stretchr/testify/require"
)

func TestWatchSnapshotWriteRetryModel(t *testing.T) {
	fixtures, err := filepath.Glob("testdata/protocol/snapshots/snapshot_write_retry/*.snapshot")
	require.NoError(t, err)
	require.NotEmpty(t, fixtures)
	for _, fixture := range fixtures {
		t.Run(strings.TrimSuffix(filepath.Base(fixture), ".snapshot"), func(t *testing.T) {
			operations, expected := readWatchModelSnapshot(t, fixture, "observe")
			replaySnapshotWriteRetry(t, operations, expected)
		})
	}
}

func replaySnapshotWriteRetry(t *testing.T, operations []string, expected string) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "watch.sqlite")
	db, err := store.Open(dbPath)
	require.NoError(t, err)
	defer db.Close()
	b, projectID := attachBroker(t, db)
	published := make(map[string]protocol.GraphSnapshot)

	for _, operation := range operations {
		switch operation {
		case "publishA", "publishB", "publishC":
			name := strings.ToLower(strings.TrimPrefix(operation, "publish"))
			source := "digraph{" + name + "}"
			b.publish(mainWorktreeID, source)
			working := supervisorModelPayload(t, b).WorkingSnapshots
			require.NotEmpty(t, working)
			graph := working[len(working)-1]
			require.Equal(t, source, graph.DOT)
			if original, exists := published[source]; exists {
				require.Equal(t, original, graph, "retrying the save must keep the live snapshot identity")
			} else {
				published[source] = graph
			}
		case "failWrites":
			_, err := db.Exec(`CREATE TRIGGER reject_snapshot_write BEFORE INSERT ON snapshots
				BEGIN SELECT RAISE(ABORT, 'test snapshot write failure'); END`)
			require.NoError(t, err)
		case "restoreWrites":
			_, err := db.Exec(`DROP TRIGGER reject_snapshot_write`)
			require.NoError(t, err)
		case "commit":
			b.archiveWorkingSetWithCommitHistory(mainWorktreeID, []vcs.CommitSummary{{Hash: "abc123", Subject: "save edits"}})
		default:
			t.Fatalf("unknown model operation %q", operation)
		}
	}

	payload := supervisorModelPayload(t, b)
	require.NoError(t, db.Close())
	reopened, err := store.Open(dbPath)
	require.NoError(t, err)
	defer reopened.Close()
	sessions, err := store.ListSessions(reopened, projectID)
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	detail, found, err := store.GetSessionDetail(reopened, sessions[0].ID)
	require.NoError(t, err)
	require.True(t, found)

	graphNames := func(snapshots []protocol.GraphSnapshot) []string {
		names := make([]string, 0, len(snapshots))
		for _, graph := range snapshots {
			names = append(names, strings.TrimSuffix(strings.TrimPrefix(graph.DOT, "digraph{"), "}"))
		}
		return names
	}
	var saved, archive []string
	for i, row := range detail.Snapshots {
		require.Equal(t, i, row.Position)
		require.True(t, published[row.Source].Timestamp.Equal(row.CreatedAt))
		saved = append(saved, strings.TrimSuffix(strings.TrimPrefix(row.Source, "digraph{"), "}"))
	}
	if len(payload.PastCollections) > 0 {
		require.Len(t, payload.PastCollections, 1)
		require.Equal(t, sessions[0].ID, payload.PastCollections[0].SessionID)
		archive = graphNames(payload.PastCollections[0].Snapshots)
	}
	disposition := detail.ClosedReason
	if detail.ClosedAt == nil {
		disposition = "open"
	}
	actual := fmt.Sprintf("(live = [%s], saved = [%s], archive = [%s], disposition = %s)",
		strings.Join(graphNames(payload.WorkingSnapshots), ", "), strings.Join(saved, ", "), strings.Join(archive, ", "), disposition)
	require.Equal(t, expected, actual)
}
