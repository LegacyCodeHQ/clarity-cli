package watch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LegacyCodeHQ/clarity/cmd/show/formatters"
	"github.com/LegacyCodeHQ/clarity/cmd/watch/protocol"
	"github.com/LegacyCodeHQ/clarity/vcs/git"
	"github.com/stretchr/testify/require"
)

func TestWatchRestartCommitBoundaryModel(t *testing.T) {
	fixtures, err := filepath.Glob("testdata/protocol/snapshots/restart_commit_boundary/*.snapshot")
	require.NoError(t, err)
	require.NotEmpty(t, fixtures)
	for _, fixture := range fixtures {
		t.Run(strings.TrimSuffix(filepath.Base(fixture), ".snapshot"), func(t *testing.T) {
			operations, expected := readWatchModelSnapshot(t, fixture, "observe")
			synctest.Test(t, func(t *testing.T) {
				replayRestartCommitBoundary(t, operations, expected)
			})
		})
	}
}

func replayRestartCommitBoundary(t *testing.T, operations []string, expected string) {
	t.Helper()
	repo := initRepoWithCommit(t)
	for _, name := range []string{"app.ts", "a.ts", "b.ts"} {
		require.NoError(t, os.WriteFile(filepath.Join(repo, name), []byte("export {};\n"), 0o644))
	}
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-m", "seed")
	linked := filepath.Join(t.TempDir(), "linked")
	runGit(t, repo, "worktree", "add", "-b", "boundary-restart", linked)
	descriptors, err := planInitialWorktrees(repo)
	require.NoError(t, err)
	require.Len(t, descriptors, 2)
	desc := descriptors[1]
	app := filepath.Join(desc.Path, "app.ts")
	require.NoError(t, os.WriteFile(app, []byte("import './a';\n"), 0o644))

	formatter, err := formatters.NewFormatter("dot")
	require.NoError(t, err)
	b, _ := newPersistedBroker(t)
	exited := make(chan struct{})
	starts := 0
	sup := &supervisor{
		b: b, opts: &watchOptions{reach: watchReachDown, depthLevel: 1, noStats: true},
		formatter: formatter, rootPath: repo, watchers: make(map[string]*worktreeWatch),
		watch: func(ctx context.Context, id, path string, opts *watchOptions, b *broker, formatter formatters.Formatter, seedRetry <-chan struct{}) error {
			if id != desc.ID {
				<-ctx.Done()
				return nil
			}
			starts++
			if starts == 1 {
				select {
				case <-exited:
				case <-ctx.Done():
				}
				return nil
			}
			return runWatchLoop(ctx, id, path, opts, b, formatter, watchNotifications{seedRetry: seedRetry})
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sup.spawnWatcher(ctx, desc)
	synctest.Wait()
	first := supervisorModelPayload(t, b)
	require.Len(t, first.WorkingSnapshots, 1)
	require.Contains(t, first.WorkingSnapshots[0].DOT, `"app.ts" -> "a.ts"`)
	list := readRestartSessionList(t, b, repo)
	require.Len(t, list, 1)
	sessionID := list[0].ID
	var commitHash string
	for _, op := range operations {
		switch op {
		case "stop":
			close(exited)
		case "commit":
			runGit(t, desc.Path, "add", "app.ts")
			runGit(t, desc.Path, "commit", "-m", "edit while the watcher is stopped")
			commitHash, err = git.GetHEADSignature(desc.Path)
			require.NoError(t, err)
		case "discard":
			runGit(t, desc.Path, "restore", "app.ts")
		case "editAgain":
			require.NoError(t, os.WriteFile(app, []byte("import './b';\n"), 0o644))
		case "restart":
			sup.reconcileWorktrees(ctx)
		case "poll":
			time.Sleep(gitStatePollInterval + debounceInterval)
		default:
			t.Fatalf("unknown model operation %q", op)
		}
		synctest.Wait()
	}
	require.Equal(t, 2, starts)
	payload := supervisorModelPayload(t, b)
	var detail protocol.PersistedSessionDetail
	readRestartRoute(t, b, repo, sessionPath(sessionID), &detail)
	disposition := detail.ClosedReason
	if detail.ClosedAt == nil {
		disposition = "open"
	}
	archived := 0
	for _, collection := range payload.PastCollections {
		require.Equal(t, sessionID, collection.SessionID)
		require.Equal(t, first.WorkingSnapshots, collection.Snapshots)
		archived += len(collection.Snapshots)
	}
	actual := fmt.Sprintf("(working = %d, archived = %d, commits = %d, disposition = %s)",
		len(payload.WorkingSnapshots), archived, len(detail.Commits), disposition)
	require.Equal(t, expected, actual)
	require.Len(t, detail.Snapshots, 1)
	require.Equal(t, first.WorkingSnapshots[0].DOT, detail.Snapshots[0].Source)
	if commitHash != "" {
		require.Equal(t, commitHash, detail.Commits[0].Hash)
		require.Equal(t, commitHash, payload.PastCollections[0].CommitHistory[0].Hash)
	}
	if len(payload.WorkingSnapshots) > 0 {
		require.Contains(t, payload.WorkingSnapshots[0].DOT, `"app.ts" -> "b.ts"`)
		list = readRestartSessionList(t, b, repo)
		require.Len(t, list, 2)
		require.NotEqual(t, sessionID, list[1].ID)
		require.Nil(t, list[1].ClosedAt)
	}
}
