package watch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LegacyCodeHQ/clarity/cmd/show/formatters"
	"github.com/LegacyCodeHQ/clarity/vcs/git"
	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/require"
)

func TestWatchCommitBoundaryModel(t *testing.T) {
	fixtures, err := filepath.Glob("testdata/protocol/snapshots/commit_boundary/*.snapshot")
	require.NoError(t, err)
	require.NotEmpty(t, fixtures)

	for _, fixture := range fixtures {
		t.Run(strings.TrimSuffix(filepath.Base(fixture), ".snapshot"), func(t *testing.T) {
			operations, expected := readWatchModelSnapshot(t, fixture, "observe")
			synctest.Test(t, func(t *testing.T) {
				replayCommitBoundary(t, operations, expected)
			})
		})
	}
}

func replayCommitBoundary(t *testing.T, operations []string, expected string) {
	t.Helper()
	dir := t.TempDir()
	initGitRepo(t, dir)
	app := filepath.Join(dir, "app.ts")
	for _, name := range []string{"app.ts", "a.ts", "b.ts"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("export {};\n"), 0o644))
	}
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "seed")
	if slices.Contains(operations, "switchBranch") || slices.Contains(operations, "detachAtOtherBranch") {
		runGit(t, dir, "switch", "-c", "watch-source")
		runGit(t, dir, "switch", "-c", "watch-destination")
		runGit(t, dir, "commit", "--allow-empty", "-m", "already on the destination branch")
		runGit(t, dir, "switch", "watch-source")
	}
	if slices.Contains(operations, "switchAtSameCommit") {
		runGit(t, dir, "branch", "watch-alias")
	}
	require.NoError(t, os.WriteFile(app, []byte("import './a';\n"), 0o644))

	opts := &watchOptions{reach: watchReachDown, depthLevel: 1}
	formatter, err := formatters.NewFormatter("dot")
	require.NoError(t, err)
	b := newMainWorktreeBroker(dir)
	publishCurrentGraph(mainWorktreeID, dir, opts, b, formatter)
	before := b.subscribe()
	require.Len(t, before, 1)
	initial := <-before
	b.unsubscribe(before)
	require.Len(t, initial.WorkingSnapshots, 1)

	events := make(chan fsnotify.Event)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	started := time.Now()
	go func() {
		done <- runWatchLoop(ctx, mainWorktreeID, dir, opts, b, formatter, watchNotifications{events: events})
	}()
	synctest.Wait()

	var commitHash string
	for _, op := range operations {
		switch op {
		case "nearPoll":
			time.Sleep(gitStatePollInterval - debounceInterval/2)
		case "notify":
			events <- fsnotify.Event{Name: app, Op: fsnotify.Write}
		case "commitChanges":
			runGit(t, dir, "add", "app.ts")
			runGit(t, dir, "commit", "-m", "archive the working graph")
			hash, err := git.GetHEADSignature(dir)
			require.NoError(t, err)
			commitHash = hash
		case "discardChanges":
			runGit(t, dir, "restore", "app.ts")
		case "editAgain":
			require.NoError(t, os.WriteFile(app, []byte("import './b';\n"), 0o644))
			events <- fsnotify.Event{Name: app, Op: fsnotify.Write}
		case "switchBranch":
			runGit(t, dir, "switch", "watch-destination")
		case "switchAtSameCommit":
			runGit(t, dir, "switch", "watch-alias")
		case "detachAtOtherBranch":
			runGit(t, dir, "switch", "--detach", "watch-destination")
		case "quiet":
			time.Sleep(debounceInterval)
		case "poll":
			time.Sleep(gitStatePollInterval - time.Since(started)%gitStatePollInterval)
		default:
			t.Fatalf("unknown model operation %q", op)
		}
		synctest.Wait()
	}

	cancel()
	require.NoError(t, <-done)
	client := b.subscribe()
	defer b.unsubscribe(client)
	require.Len(t, client, 1)
	payload := <-client

	var archived int
	var commits []string
	for _, collection := range payload.PastCollections {
		archived += len(collection.Snapshots)
		for _, commit := range collection.CommitHistory {
			commits = append(commits, commit.Hash)
		}
	}
	require.Equal(t, expected, fmt.Sprintf("(working = %d, archived = %d, commits = %d)",
		len(payload.WorkingSnapshots), archived, len(commits)))
	if commitHash != "" {
		require.Equal(t, []string{commitHash}, commits)
		require.Len(t, payload.PastCollections, 1)
		require.Equal(t, initial.WorkingSnapshots, payload.PastCollections[0].Snapshots)
	}
	if len(payload.WorkingSnapshots) > 0 {
		if commitHash == "" {
			require.Equal(t, initial.WorkingSnapshots, payload.WorkingSnapshots)
			return
		}
		require.Greater(t, payload.WorkingSnapshots[0].ID, initial.WorkingSnapshots[0].ID)
		require.Equal(t, mainWorktreeID, payload.WorkingSnapshots[0].WorktreeID)
		require.Contains(t, payload.WorkingSnapshots[0].DOT, "b.ts")
	}
}
