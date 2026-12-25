package watch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/LegacyCodeHQ/clarity/cmd/show/formatters"
	"github.com/LegacyCodeHQ/clarity/cmd/watch/protocol"
	"github.com/LegacyCodeHQ/clarity/cmd/watch/store"
	"github.com/LegacyCodeHQ/clarity/vcs/git"
	"github.com/stretchr/testify/require"
)

func TestWatchWorktreeReplacementModel(t *testing.T) {
	fixtures, err := filepath.Glob("testdata/protocol/snapshots/worktree_replacement/*.snapshot")
	require.NoError(t, err)
	require.NotEmpty(t, fixtures)

	for _, fixture := range fixtures {
		t.Run(strings.TrimSuffix(filepath.Base(fixture), ".snapshot"), func(t *testing.T) {
			operations, expected := readWatchModelSnapshot(t, fixture, "observe")
			synctest.Test(t, func(t *testing.T) {
				replayWorktreeReplacement(t, operations, expected)
			})
		})
	}
}

func replayWorktreeReplacement(t *testing.T, operations []string, expected string) {
	t.Helper()
	repo := initRepoWithCommit(t)
	for _, name := range []string{"app.ts", "a.ts", "b.ts"} {
		require.NoError(t, os.WriteFile(filepath.Join(repo, name), []byte("export {};\n"), 0o644))
	}
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-m", "seed sources")

	base, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	path := filepath.Join(base, "same-path")
	app := filepath.Join(path, "app.ts")
	runGit(t, repo, "worktree", "add", "-b", "feature-a", path)
	require.NoError(t, os.WriteFile(app, []byte("import './a';\n"), 0o644))
	originalGitDir, err := git.GetGitDir(path)
	require.NoError(t, err)

	b := newBroker()
	db := openPersistenceTestDB(t)
	projectID, err := store.EnsureProject(db, "worktree-replacement-model")
	require.NoError(t, err)
	runID, err := store.OpenRun(db, projectID, 1)
	require.NoError(t, err)
	b.enablePersistence(db, projectID, runID)

	formatter, err := formatters.NewFormatter("dot")
	require.NoError(t, err)
	opts := &watchOptions{reach: watchReachDown, depthLevel: 1}
	releaseOld := make(chan struct{})
	stopTest := make(chan struct{})
	defer close(stopTest)
	var originalID string
	s := &supervisor{
		b:         b,
		opts:      opts,
		formatter: formatter,
		rootPath:  repo,
		watchers:  make(map[string]*worktreeWatch),
		watch: func(ctx context.Context, id, _ string, _ *watchOptions, b *broker, _ formatters.Formatter, _ <-chan struct{}) error {
			if id != mainWorktreeID && originalID == "" {
				originalID = id
				// A build may have produced its DOT just before the old
				// watch was cancelled, then publish it after replacement.
				select {
				case <-releaseOld:
					b.publish(id, "digraph { late_old_graph; }")
				case <-stopTest:
				}
				return nil
			}
			<-ctx.Done()
			return nil
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.reconcileWorktrees(ctx)
	synctest.Wait()
	require.NotEmpty(t, originalID)
	initial := supervisorModelPayload(t, b)
	require.Len(t, initial.WorkingSnapshots, 1)
	require.Equal(t, originalID, initial.WorkingSnapshots[0].WorktreeID)

	for _, operation := range operations {
		switch operation {
		case "removeWorktree":
			runGit(t, repo, "worktree", "remove", "--force", path)
		case "recreateWorktree":
			runGit(t, repo, "worktree", "add", "-b", "feature-b", path)
			require.NoError(t, os.WriteFile(app, []byte("import './b';\n"), 0o644))
			newGitDir, err := git.GetGitDir(path)
			require.NoError(t, err)
			require.Equal(t, originalGitDir, newGitDir, "the reproduction reuses Git's administrative path too")
		case "reconcile":
			s.reconcileWorktrees(ctx)
		case "lateOriginalGraph":
			close(releaseOld)
		case "switchBranch":
			runGit(t, path, "switch", "-c", "renamed-feature")
		default:
			t.Fatalf("unknown model operation %q", operation)
		}
		synctest.Wait()
	}

	payload := supervisorModelPayload(t, b)
	var linkedTabs int
	for _, tree := range payload.Worktrees {
		if tree.Kind == protocol.WorktreeKindLinked {
			linkedTabs++
		}
	}
	var originalLive, originalArchived, replacementLive []protocol.GraphSnapshot
	for _, snapshot := range payload.WorkingSnapshots {
		if snapshot.WorktreeID == originalID {
			originalLive = append(originalLive, snapshot)
		} else {
			replacementLive = append(replacementLive, snapshot)
		}
	}
	for _, collection := range payload.PastCollections {
		if collection.WorktreeID == originalID {
			originalArchived = append(originalArchived, collection.Snapshots...)
		}
	}
	require.Equal(t, expected, fmt.Sprintf("(tabs = %d, originalLive = %d, originalArchived = %d, replacementLive = %d)",
		linkedTabs, len(originalLive), len(originalArchived), len(replacementLive)))

	sessions, err := store.ListSessions(db, projectID)
	require.NoError(t, err)
	require.Len(t, sessions, linkedTabs)
	if len(replacementLive) == 0 {
		require.Equal(t, initial.WorkingSnapshots, originalLive)
		return
	}
	require.Equal(t, initial.WorkingSnapshots, originalArchived)
	require.Contains(t, replacementLive[0].DOT, "b.ts")
	for _, session := range sessions {
		if session.WorktreeID == originalID {
			require.Equal(t, "worktree_removed", session.ClosedReason)
		} else {
			require.Equal(t, replacementLive[0].WorktreeID, session.WorktreeID)
			require.Empty(t, session.ClosedReason)
		}
		require.Equal(t, 1, session.SnapshotCount)
	}
}
