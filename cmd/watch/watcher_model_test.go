package watch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LegacyCodeHQ/clarity/cmd/show/formatters"
	"github.com/LegacyCodeHQ/clarity/vcs/git"
	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/require"
)

func TestWatchOverflowModel(t *testing.T) {
	fixtures, err := filepath.Glob("testdata/protocol/snapshots/overflow/*.snapshot")
	require.NoError(t, err)
	require.NotEmpty(t, fixtures)

	for _, fixture := range fixtures {
		t.Run(strings.TrimSuffix(filepath.Base(fixture), ".snapshot"), func(t *testing.T) {
			operations, expected := readWatchModelSnapshot(t, fixture, "observe")
			synctest.Test(t, func(t *testing.T) {
				replayWatchOverflow(t, operations, expected)
			})
		})
	}
}

func replayWatchOverflow(t *testing.T, operations []string, expected string) {
	t.Helper()
	dir := t.TempDir()
	initGitRepo(t, dir)
	app := filepath.Join(dir, "app.ts")
	require.NoError(t, os.WriteFile(app, []byte("export {};\n"), 0o644))
	for _, name := range []string{"a", "b", "c"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name+".ts"), []byte("export {};\n"), 0o644))
	}
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "seed")

	opts := &watchOptions{all: true, noStats: true}
	formatter, err := formatters.NewFormatter("dot")
	require.NoError(t, err)
	graphIDs := make(map[string]int)
	writeGraph := func(name string, id int) {
		t.Helper()
		require.NoError(t, os.WriteFile(app, []byte(fmt.Sprintf("import './%s';\n", name)), 0o644))
		dot, err := buildGraph(dir, opts, formatter)
		require.NoError(t, err)
		require.NotContains(t, graphIDs, dot, "each disk revision must produce a distinct graph")
		graphIDs[dot] = id
	}
	writeGraph("a", 1)
	initialGitState, err := git.GetRepositoryStateSignature(dir)
	require.NoError(t, err)

	b := newMainWorktreeBroker(dir)
	publishCurrentGraph(mainWorktreeID, dir, opts, b, formatter)
	errs := make(chan error)
	droppedDir := filepath.Join(dir, "new-source-dir")
	watched := false
	notifications := watchNotifications{
		errors: errs,
		add: func(path string) error {
			if path == droppedDir {
				watched = true
			}
			return nil
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- runWatchLoop(ctx, mainWorktreeID, dir, opts, b, formatter, notifications)
	}()
	synctest.Wait()

	directoryCreated := false
	for _, op := range operations {
		switch op {
		case "lostWriteB":
			writeGraph("b", 2)
		case "lostWriteC":
			writeGraph("c", 3)
		case "lostCreate":
			require.NoError(t, os.Mkdir(droppedDir, 0o755))
			directoryCreated = true
		case "unchangedPoll":
			actualGitState, err := git.GetRepositoryStateSignature(dir)
			require.NoError(t, err)
			require.Equal(t, initialGitState, actualGitState)
			time.Sleep(gitStatePollInterval)
		case "overflow":
			errs <- fmt.Errorf("watch backend: %w", fsnotify.ErrEventOverflow)
		case "otherError":
			errs <- errors.New("unrelated watcher error")
		case "quiet":
			time.Sleep(debounceInterval)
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
	require.NotEmpty(t, payload.WorkingSnapshots)
	latest := payload.WorkingSnapshots[len(payload.WorkingSnapshots)-1]
	visible, ok := graphIDs[latest.DOT]
	require.True(t, ok, "broker published an unexpected graph: %s", latest.DOT)

	directory := "absent"
	if directoryCreated {
		directory = "unwatched"
		if watched {
			directory = "watched"
		}
	}
	require.Equal(t, expected, fmt.Sprintf("(visible = %d, published = %d, directory = %s)",
		visible, len(payload.WorkingSnapshots), directory))
}
