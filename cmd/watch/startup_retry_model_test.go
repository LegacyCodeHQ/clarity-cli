package watch

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LegacyCodeHQ/clarity/cmd/show/formatters"
	"github.com/LegacyCodeHQ/clarity/vcs/git"
	"github.com/stretchr/testify/require"
)

func TestWatchStartupRetryModel(t *testing.T) {
	fixtures, err := filepath.Glob("testdata/protocol/snapshots/startup_retry/*.snapshot")
	require.NoError(t, err)
	require.NotEmpty(t, fixtures)
	for _, fixture := range fixtures {
		t.Run(strings.TrimSuffix(filepath.Base(fixture), ".snapshot"), func(t *testing.T) {
			operations, expected := readWatchModelSnapshot(t, fixture, "observe")
			synctest.Test(t, func(t *testing.T) {
				replayStartupRetry(t, operations, expected)
			})
		})
	}
}

func replayStartupRetry(t *testing.T, operations []string, expected string) {
	t.Helper()
	dir := t.TempDir()
	initGitRepo(t, dir)
	app := filepath.Join(dir, "app.ts")
	require.NoError(t, os.WriteFile(app, []byte("import './helper';\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "helper.ts"), []byte("export {};\n"), 0o644))
	gitState, err := git.GetRepositoryState(dir)
	require.NoError(t, err)
	dirtySources, err := fingerprintDirtySources(dir, gitState)
	require.NoError(t, err)
	dot, err := formatters.NewFormatter("dot")
	require.NoError(t, err)
	formatter := &missedWriteFormatter{Formatter: dot}
	b := newBroker()
	beginLoop := make(chan struct{})
	sup := &supervisor{
		b:         b,
		opts:      &watchOptions{reach: watchReachDown, depthLevel: 1, noStats: true},
		formatter: formatter,
		watchers:  make(map[string]*worktreeWatch),
		watch: func(ctx context.Context, id, path string, opts *watchOptions, b *broker, formatter formatters.Formatter, seedRetry <-chan struct{}) error {
			<-beginLoop
			return runWatchLoop(ctx, id, path, opts, b, formatter, watchNotifications{seedRetry: seedRetry})
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := time.Now()
	for _, op := range operations {
		switch op {
		case "seed":
			sup.spawnWatcher(ctx, descriptorForMain(dir, "main"))
			close(beginLoop)
		case "failNextBuild":
			formatter.nextError = &fs.PathError{Op: "open", Path: app, Err: fs.ErrNotExist}
		case "poll":
			unchanged, err := git.GetRepositoryState(dir)
			require.NoError(t, err)
			require.Equal(t, gitState, unchanged)
			fingerprint, err := fingerprintDirtySources(dir, unchanged)
			require.NoError(t, err)
			require.Equal(t, dirtySources, fingerprint)
			time.Sleep(gitStatePollInterval - time.Since(started)%gitStatePollInterval)
		case "quiet":
			time.Sleep(debounceInterval)
		default:
			t.Fatalf("unknown model operation %q", op)
		}
		synctest.Wait()
	}
	cancel()
	synctest.Wait()

	payload := supervisorModelPayload(t, b)
	require.Len(t, payload.Worktrees, 1)
	require.True(t, payload.Worktrees[0].Active)
	for _, graph := range payload.WorkingSnapshots {
		require.Contains(t, graph.DOT, `"app.ts" -> "helper.ts"`)
	}
	actual := fmt.Sprintf("(published = %d, builds = %d)", len(payload.WorkingSnapshots), formatter.builds)
	require.Equal(t, expected, actual)
}
