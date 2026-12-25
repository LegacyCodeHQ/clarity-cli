package watch

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/LegacyCodeHQ/clarity/cmd/show/formatters"
	"github.com/LegacyCodeHQ/clarity/cmd/watch/protocol"
	"github.com/LegacyCodeHQ/clarity/vcs"
	"github.com/LegacyCodeHQ/clarity/vcs/git"
	"github.com/stretchr/testify/require"
)

func TestWatchResumedArchiveModel(t *testing.T) {
	fixtures, err := filepath.Glob("testdata/protocol/snapshots/resumed_archive/*.snapshot")
	require.NoError(t, err)
	require.NotEmpty(t, fixtures)
	for _, fixture := range fixtures {
		t.Run(strings.TrimSuffix(filepath.Base(fixture), ".snapshot"), func(t *testing.T) {
			operations, expected := readWatchModelSnapshot(t, fixture, "observe")
			replayResumedArchive(t, operations, expected)
		})
	}
}

func replayResumedArchive(t *testing.T, operations []string, expected string) {
	t.Helper()
	repo := t.TempDir()
	initGitRepo(t, repo)
	for _, file := range []string{"app.ts", "a.ts", "b.ts", "c.ts"} {
		require.NoError(t, os.WriteFile(filepath.Join(repo, file), []byte("export {};\n"), 0o644))
	}
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-m", "seed")

	removed := slices.Contains(operations, "removeWorktree")
	desc := protocol.WorktreeDescriptor{ID: mainWorktreeID, Path: repo, Kind: protocol.WorktreeKindMain, Active: true}
	if removed {
		desc.Path = filepath.Join(t.TempDir(), "linked")
		runGit(t, repo, "worktree", "add", "-b", "linked-feature", desc.Path)
		id, err := linkedWorktreeID(desc.Path)
		require.NoError(t, err)
		desc.ID = id
		desc.Kind = protocol.WorktreeKindLinked
	}
	dir, worktreeID := desc.Path, desc.ID
	app := filepath.Join(dir, "app.ts")

	db := openPersistenceTestDB(t)
	formatter, err := formatters.NewFormatter("dot")
	require.NoError(t, err)
	opts := &watchOptions{reach: watchReachDown, depthLevel: 1, noStats: true}
	attach := func() *broker {
		b, _ := attachBroker(t, db)
		b.registerWorktree(desc)
		return b
	}
	b := attach()
	graphs := make(map[string]string)
	var beforeArchive []protocol.GraphSnapshot
	for _, op := range operations {
		switch op {
		case "recordA", "recordB", "recordC":
			name := strings.ToLower(strings.TrimPrefix(op, "record"))
			require.NoError(t, os.WriteFile(app, []byte(fmt.Sprintf("import './%s';\n", name)), 0o644))
			publishCurrentGraph(worktreeID, dir, opts, b, formatter)
			snapshots := resumedArchivePayload(t, b).WorkingSnapshots
			require.NotEmpty(t, snapshots)
			dot := snapshots[len(snapshots)-1].DOT
			require.NotContains(t, graphs, dot, "edits must produce distinct graphs")
			graphs[dot] = name
		case "restart":
			b = attach()
			publishCurrentGraph(worktreeID, dir, opts, b, formatter)
		case "commit":
			beforeArchive = resumedArchivePayload(t, b).WorkingSnapshots
			oldHead, err := git.GetHEADSignature(dir)
			require.NoError(t, err)
			runGit(t, dir, "add", "app.ts")
			runGit(t, dir, "commit", "-m", "save watched edits")
			newHead, err := git.GetHEADSignature(dir)
			require.NoError(t, err)
			commits, err := git.GetCommitHistory(dir, oldHead, newHead)
			require.NoError(t, err)
			b.archiveWorkingSetWithCommitHistory(worktreeID, commits)
			publishCurrentGraph(worktreeID, dir, opts, b, formatter)
		case "removeWorktree":
			beforeArchive = resumedArchivePayload(t, b).WorkingSnapshots
			runGit(t, repo, "worktree", "remove", "--force", dir)
			publishCurrentGraph(worktreeID, dir, opts, b, formatter)
		default:
			t.Fatalf("unknown operation %q", op)
		}
	}

	graph := resumedArchivePayload(t, b)
	require.Empty(t, graph.WorkingSnapshots)
	require.Len(t, graph.PastCollections, 1)
	collection := graph.PastCollections[0]
	require.Equal(t, worktreeID, collection.WorktreeID)
	index := slices.IndexFunc(graph.Worktrees, func(w protocol.WorktreeDescriptor) bool { return w.ID == worktreeID })
	require.NotEqual(t, -1, index)
	require.Equal(t, !removed, graph.Worktrees[index].Active)
	list := readRestartSessionList(t, b, repo)
	require.Len(t, list, 1)
	require.Equal(t, list[0].ID, collection.SessionID)
	var saved protocol.PersistedSessionDetail
	readRestartRoute(t, b, repo, sessionPath(collection.SessionID), &saved)
	require.Len(t, saved.Snapshots, len(graphs))
	if removed {
		require.Equal(t, "worktree_removed", list[0].ClosedReason)
		require.Empty(t, saved.Commits)
	} else {
		require.Equal(t, "committed", list[0].ClosedReason)
		require.Len(t, saved.Commits, 1)
	}

	var timeline []string
	for _, snapshot := range collection.Snapshots {
		timeline = append(timeline, graphs[snapshot.DOT])
	}
	actual := fmt.Sprintf("(entries = %d, timeline = [%s])", len(graph.PastCollections), strings.Join(timeline, ", "))
	require.Equal(t, expected, actual)
	require.Equal(t, beforeArchive, collection.Snapshots[len(collection.Snapshots)-len(beforeArchive):])
}

func TestWatchResumedArchiveRecoversSnapshotsAfterWorkingRollover(t *testing.T) {
	db := openPersistenceTestDB(t)
	before, _ := attachBroker(t, db)
	before.publish(mainWorktreeID, "digraph g0 {}")
	b, _ := attachBroker(t, db)
	for i := 0; i <= maxSnapshots; i++ {
		b.publish(mainWorktreeID, fmt.Sprintf("digraph g%d {}", i))
	}
	working := resumedArchivePayload(t, b).WorkingSnapshots
	require.Len(t, working, maxSnapshots)
	b.archiveWorkingSetWithCommitHistory(mainWorktreeID, []vcs.CommitSummary{{Hash: "abc123", Subject: "save"}})
	archives := resumedArchivePayload(t, b).PastCollections
	require.Len(t, archives, 1)
	snapshots := archives[0].Snapshots
	require.Len(t, snapshots, maxSnapshots+1)
	require.Equal(t, "digraph g0 {}", snapshots[0].DOT)
	require.Equal(t, working, snapshots[1:])
	ids := make(map[int64]bool, len(snapshots))
	for _, snapshot := range snapshots {
		require.False(t, ids[snapshot.ID], "duplicate archived snapshot ID %d", snapshot.ID)
		ids[snapshot.ID] = true
	}
}

func resumedArchivePayload(t *testing.T, b *broker) protocol.GraphStreamPayload {
	t.Helper()
	ch := b.subscribe()
	defer b.unsubscribe(ch)
	require.Len(t, ch, 1)
	return <-ch
}
