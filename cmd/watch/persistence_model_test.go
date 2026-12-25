package watch

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/LegacyCodeHQ/clarity/cmd/watch/protocol"
	"github.com/LegacyCodeHQ/clarity/cmd/watch/store"
	"github.com/LegacyCodeHQ/clarity/vcs"
	"github.com/stretchr/testify/require"
)

func TestWatchPersistedArchiveModel(t *testing.T) {
	fixtures, err := filepath.Glob("testdata/protocol/snapshots/persisted_archive/*.snapshot")
	require.NoError(t, err)
	require.NotEmpty(t, fixtures)

	for _, fixture := range fixtures {
		t.Run(strings.TrimSuffix(filepath.Base(fixture), ".snapshot"), func(t *testing.T) {
			operations, expected := readWatchModelSnapshot(t, fixture, "reopen")
			synctest.Test(t, func(t *testing.T) {
				replayPersistedArchive(t, operations, expected)
			})
		})
	}
}

func replayPersistedArchive(t *testing.T, operations []string, expected string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "watch.sqlite")
	db, err := store.Open(path)
	require.NoError(t, err)
	defer db.Close()
	projectID, err := store.EnsureProject(db, "archive-model")
	require.NoError(t, err)
	runID, err := store.OpenRun(db, projectID, 1)
	require.NoError(t, err)

	const linked = "wt-linked"
	const commitHash = "1234567"
	b := newBroker()
	b.enablePersistence(db, projectID, runID)
	b.registerWorktree(protocol.WorktreeDescriptor{ID: linked, Kind: protocol.WorktreeKindLinked, Active: true})

	var heldConnection *sql.Conn
	var writing, closing <-chan struct{}
	var published []protocol.GraphSnapshot
	for _, operation := range operations {
		switch operation {
		case "publish":
			require.Nil(t, heldConnection)
			// The store uses a single connection. Reserving it pauses any
			// SQLite work while the broker publishes to its subscribers.
			conn, err := db.Conn(context.Background())
			require.NoError(t, err)
			defer conn.Close()
			heldConnection = conn
			source := fmt.Sprintf("digraph { snapshot%d }", len(published))
			writing = startArchiveModelOperation(func() { b.publish(linked, source) })
			synctest.Wait()
			payload := subscribeForArchiveModel(t, b)
			require.Len(t, payload.WorkingSnapshots, len(published)+1)
			snapshot := payload.WorkingSnapshots[len(published)]
			require.Equal(t, source, snapshot.DOT)
			published = append(published, snapshot)
		case "writeDone":
			require.NotNil(t, heldConnection)
			require.NoError(t, heldConnection.Close())
			heldConnection = nil
			<-writing
		case "finishWorktree":
			closing = startArchiveModelOperation(func() { b.markWorktreeFinished(linked) })
		case "finishCommit":
			closing = startArchiveModelOperation(func() {
				b.archiveWorkingSetWithCommitHistory(linked, []vcs.CommitSummary{{Hash: commitHash, Subject: "archive graph"}})
			})
		case "discard":
			closing = startArchiveModelOperation(func() { b.clearWorkingSet(linked) })
		default:
			t.Fatalf("unknown model operation %q", operation)
		}
		synctest.Wait()
	}

	require.Nil(t, heldConnection)
	require.NotNil(t, closing)
	<-closing
	payload := subscribeForArchiveModel(t, b)
	require.Empty(t, payload.WorkingSnapshots)

	require.NoError(t, db.Close())
	reopened, err := store.Open(path)
	require.NoError(t, err)
	defer reopened.Close()
	sessions, err := store.ListSessions(reopened, projectID)
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	session := sessions[0]
	detail, found, err := store.GetSessionDetail(reopened, session.ID)
	require.NoError(t, err)
	require.True(t, found)

	disposition := session.ClosedReason
	switch disposition {
	case "":
		disposition = "open"
	case "worktree_removed":
		disposition = "worktreeRemoved"
	}
	archived := 0
	association := "noArchive"
	if len(payload.PastCollections) > 0 {
		require.Len(t, payload.PastCollections, 1)
		collection := payload.PastCollections[0]
		archived = len(collection.Snapshots)
		require.Equal(t, published, collection.Snapshots)
		if collection.SessionID == session.ID {
			association = "linked"
		}
	}
	require.Equal(t, expected, fmt.Sprintf("(archived = %d, saved = %d, sessions = %d, disposition = %s, association = %s)",
		archived, len(detail.Snapshots), len(sessions), disposition, association))
	require.NotNil(t, session.ClosedAt)
	for position, snapshot := range detail.Snapshots {
		require.Equal(t, position, snapshot.Position)
		require.Equal(t, published[position].DOT, snapshot.Source)
		require.True(t, published[position].Timestamp.Equal(snapshot.CreatedAt))
	}
	if disposition == "committed" {
		require.Len(t, detail.Commits, 1)
		require.Equal(t, commitHash, detail.Commits[0].Hash)
	} else {
		require.Empty(t, detail.Commits)
	}
}

func startArchiveModelOperation(operation func()) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		operation()
	}()
	return done
}

func subscribeForArchiveModel(t *testing.T, b *broker) protocol.GraphStreamPayload {
	t.Helper()
	ch := b.subscribe()
	defer b.unsubscribe(ch)
	require.Len(t, ch, 1)
	return <-ch
}
