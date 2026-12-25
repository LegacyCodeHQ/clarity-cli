package watch

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LegacyCodeHQ/clarity/cmd/show/formatters"
	"github.com/LegacyCodeHQ/clarity/cmd/watch/protocol"
	"github.com/LegacyCodeHQ/clarity/cmd/watch/store"
	"github.com/LegacyCodeHQ/clarity/vcs/git"
	"github.com/stretchr/testify/require"
)

func TestWatchOfflineCommitModel(t *testing.T) {
	fixtures, err := filepath.Glob("testdata/protocol/snapshots/offline_commit/*.snapshot")
	require.NoError(t, err)
	require.NotEmpty(t, fixtures)
	for _, fixture := range fixtures {
		t.Run(strings.TrimSuffix(filepath.Base(fixture), ".snapshot"), func(t *testing.T) {
			operations, expected := readWatchModelSnapshot(t, fixture, "observe")
			replayOfflineCommit(t, operations, expected)
		})
	}
}

func replayOfflineCommit(t *testing.T, operations []string, expected string) {
	t.Helper()
	dir := t.TempDir()
	initGitRepo(t, dir)
	app := filepath.Join(dir, "app.ts")
	for _, name := range []string{"app.ts", "a.ts", "other.ts", "removed.ts"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("export {};\n"), 0o644))
	}
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "seed")
	writeApp := func(source string) {
		t.Helper()
		require.NoError(t, os.WriteFile(app, []byte(source), 0o644))
	}
	writeApp("import './a';\n")
	// Exercise evidence for modified, new, and deleted files in the same commit.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "new.ts"), []byte("export const fresh = 1;\n"), 0o644))
	require.NoError(t, os.Remove(filepath.Join(dir, "removed.ts")))

	databasePath := filepath.Join(t.TempDir(), "sessions.db")
	db, err := store.Open(databasePath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	attach := func() *broker {
		b, _ := attachBroker(t, db)
		b.registerWorktree(descriptorForMain(dir, ""))
		return b
	}
	b := attach()
	opts := &watchOptions{reach: watchReachDown, depthLevel: 1, noStats: true}
	formatter, err := formatters.NewFormatter("dot")
	require.NoError(t, err)
	publishCurrentGraph(mainWorktreeID, dir, opts, b, formatter)

	list := readRestartSessionList(t, b, dir)
	require.Len(t, list, 1)
	require.Nil(t, list[0].ClosedAt)
	originalID := list[0].ID
	var original protocol.PersistedSessionDetail
	readRestartRoute(t, b, dir, sessionPath(originalID), &original)
	require.Len(t, original.Snapshots, 1)

	commit := func(files ...string) {
		t.Helper()
		require.Nil(t, b)
		runGit(t, dir, append([]string{"add", "--"}, files...)...)
		runGit(t, dir, "commit", "-m", "made offline")
	}
	for _, op := range operations {
		switch op {
		case "stop":
			b = nil
			require.NoError(t, db.Close())
		case "commitWatched":
			commit("app.ts", "new.ts", "removed.ts")
		case "discardThenCommitOther":
			runGit(t, dir, "restore", "app.ts", "removed.ts")
			require.NoError(t, os.Remove(filepath.Join(dir, "new.ts")))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "other.ts"), []byte("export const other = 2;\n"), 0o644))
			commit("other.ts")
		case "commitDifferentContent":
			writeApp("import './a';\nexport const unrelated = 3;\n")
			commit("app.ts", "new.ts", "removed.ts")
		case "commitOnAnotherBranch":
			runGit(t, dir, "switch", "-c", "different-branch")
			commit("app.ts", "new.ts", "removed.ts")
		case "commitThenAnother":
			runGit(t, dir, "commit", "--allow-empty", "-m", "another commit")
		case "seed":
			if b == nil {
				db, err = store.Open(databasePath)
				require.NoError(t, err)
				b = attach()
			}
			publishCurrentGraph(mainWorktreeID, dir, opts, b, formatter)
		default:
			t.Fatalf("unknown operation %q", op)
		}
	}

	graph := supervisorModelPayload(t, b)
	list = readRestartSessionList(t, b, dir)
	var recovered protocol.PersistedSessionDetail
	readRestartRoute(t, b, dir, sessionPath(originalID), &recovered)
	require.Equal(t, original.Snapshots, recovered.Snapshots)
	disposition := recovered.ClosedReason
	if recovered.ClosedAt == nil {
		disposition = "open"
	}
	actual := fmt.Sprintf("(sessions = %d, saved = %d, live = %d, commits = %d, disposition = %s)",
		len(list), len(recovered.Snapshots), len(graph.WorkingSnapshots), len(recovered.Commits), disposition)
	require.Equal(t, expected, actual)
	if disposition == "committed" {
		head, err := git.GetHEADSignature(dir)
		require.NoError(t, err)
		require.Equal(t, head, recovered.Commits[0].Hash)
	}
	require.Equal(t, uint64(1), graph.SessionListRevision)
}
