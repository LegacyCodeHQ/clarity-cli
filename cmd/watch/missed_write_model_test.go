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
	"github.com/LegacyCodeHQ/clarity/depgraph"
	"github.com/LegacyCodeHQ/clarity/vcs/git"
	"github.com/stretchr/testify/require"
)

type missedWriteFormatter struct {
	formatters.Formatter
	builds    int
	nextError error
}

func (f *missedWriteFormatter) Format(graph depgraph.FileDependencyGraph, opts formatters.RenderOptions) (string, error) {
	f.builds++
	if f.nextError != nil {
		err := f.nextError
		f.nextError = nil
		return "", err
	}
	return f.Formatter.Format(graph, opts)
}

func TestWatchMissedWriteModel(t *testing.T) {
	fixtures, err := filepath.Glob("testdata/protocol/snapshots/missed_write/*.snapshot")
	require.NoError(t, err)
	require.NotEmpty(t, fixtures)

	for _, fixture := range fixtures {
		name := strings.TrimSuffix(filepath.Base(fixture), ".snapshot")
		t.Run(name, func(t *testing.T) {
			operations, expected := readWatchModelSnapshot(t, fixture, "observe")
			synctest.Test(t, func(t *testing.T) {
				replayMissedWrite(t, strings.Contains(name, "Untracked"), operations, expected)
			})
		})
	}
}

func replayMissedWrite(t *testing.T, untracked bool, operations []string, expected string) {
	t.Helper()
	dir := t.TempDir()
	initGitRepo(t, dir)
	app := filepath.Join(dir, "app with space.ts")
	sources := []string{"a.ts", "b.ts"}
	if !untracked {
		sources = append(sources, filepath.Base(app))
	}
	for _, name := range sources {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("export {};\n"), 0o644))
	}
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "seed")
	const graphA = "import './a';\n"
	const graphB = "import './b';\n"
	require.NoError(t, os.WriteFile(app, []byte(graphA), 0o644))
	baselineTime := time.Unix(1700000000, 0)
	require.NoError(t, os.Chtimes(app, baselineTime, baselineTime))
	baselineInfo, err := os.Stat(app)
	require.NoError(t, err)
	initialGitState, err := git.GetRepositoryStateSignature(dir)
	require.NoError(t, err)

	opts := &watchOptions{all: true, noStats: true}
	dot, err := formatters.NewFormatter("dot")
	require.NoError(t, err)
	formatter := &missedWriteFormatter{Formatter: dot}
	b := newMainWorktreeBroker(dir)
	publishCurrentGraph(mainWorktreeID, dir, opts, b, formatter)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	started := time.Now()
	go func() {
		done <- runWatchLoop(ctx, mainWorktreeID, dir, opts, b, formatter, watchNotifications{})
	}()
	synctest.Wait()

	for _, operation := range operations {
		switch operation {
		case "writeB":
			require.NoError(t, os.WriteFile(app, []byte(graphB), 0o644))
		case "restoreA":
			require.NoError(t, os.WriteFile(app, []byte(graphA), 0o644))
		case "writeBWithSameMetadata":
			require.NoError(t, os.WriteFile(app, []byte(graphB), 0o644))
			require.NoError(t, os.Chtimes(app, baselineTime, baselineTime))
			info, err := os.Stat(app)
			require.NoError(t, err)
			require.Equal(t, baselineInfo.Size(), info.Size())
			require.Equal(t, baselineInfo.ModTime(), info.ModTime())
		case "failNextBuild":
			formatter.nextError = &fs.PathError{Op: "open", Path: app, Err: fs.ErrNotExist}
		case "poll":
			state, err := git.GetRepositoryStateSignature(dir)
			require.NoError(t, err)
			require.Equal(t, initialGitState, state, "Git's checkout and status must stay unchanged during the replay")
			time.Sleep(gitStatePollInterval - time.Since(started)%gitStatePollInterval)
		case "quiet":
			time.Sleep(debounceInterval)
		default:
			t.Fatalf("unknown model operation %q", operation)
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
	latest := payload.WorkingSnapshots[len(payload.WorkingSnapshots)-1].DOT
	visible := 1
	if strings.Contains(latest, `"app with space.ts" -> "b.ts"`) {
		visible = 2
	} else {
		require.Contains(t, latest, `"app with space.ts" -> "a.ts"`)
	}
	require.Equal(t, expected, fmt.Sprintf("(visible = %d, published = %d, builds = %d)",
		visible, len(payload.WorkingSnapshots), formatter.builds))
}
