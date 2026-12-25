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
	"github.com/LegacyCodeHQ/clarity/cmd/watch/protocol"
	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/require"
)

func TestWatchSupervisorRestartModel(t *testing.T) {
	fixtures, err := filepath.Glob("testdata/protocol/snapshots/watcher_restart/*.snapshot")
	require.NoError(t, err)
	require.NotEmpty(t, fixtures)

	for _, fixture := range fixtures {
		name := strings.TrimSuffix(filepath.Base(fixture), ".snapshot")
		t.Run(name, func(t *testing.T) {
			operations, expected := readWatchModelSnapshot(t, fixture, "observe")
			synctest.Test(t, func(t *testing.T) {
				replayWatcherRestart(t, strings.HasPrefix(name, "mainWatcher"), operations, expected)
			})
		})
	}
}

func replayWatcherRestart(t *testing.T, main bool, operations []string, expected string) {
	t.Helper()
	repo := initRepoWithCommit(t)
	for _, name := range []string{"app.ts", "a.ts", "b.ts", "c.ts"} {
		require.NoError(t, os.WriteFile(filepath.Join(repo, name), []byte("export {};\n"), 0o644))
	}
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-m", "seed sources")
	if !main {
		runGit(t, repo, "worktree", "add", "-b", "watch-restart", filepath.Join(t.TempDir(), "linked"))
	}

	descriptors, err := planInitialWorktrees(repo)
	require.NoError(t, err)
	desc := descriptors[len(descriptors)-1]
	app := filepath.Join(desc.Path, "app.ts")
	require.NoError(t, os.WriteFile(app, []byte("import './a';\n"), 0o644))

	opts := &watchOptions{reach: watchReachDown, depthLevel: 1}
	formatter, err := formatters.NewFormatter("dot")
	require.NoError(t, err)
	b := newBroker()
	var starts int
	exit := make(chan error)
	events := make(chan fsnotify.Event, 1)
	s := &supervisor{
		b:         b,
		opts:      opts,
		formatter: formatter,
		rootPath:  descriptors[0].Path,
		watchers:  make(map[string]*worktreeWatch),
		watch: func(ctx context.Context, id, path string, opts *watchOptions, b *broker, formatter formatters.Formatter, seedRetry <-chan struct{}) error {
			if id == desc.ID {
				starts++
				if starts == 1 {
					select {
					case err := <-exit:
						return err
					case <-ctx.Done():
						return nil
					}
				}
				return runWatchLoop(ctx, id, path, opts, b, formatter, watchNotifications{events: events, seedRetry: seedRetry})
			}
			<-ctx.Done()
			return nil
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.spawnWatcher(ctx, desc)
	synctest.Wait()

	first := supervisorModelPayload(t, b)
	require.Len(t, first.WorkingSnapshots, 1)
	graphA := first.WorkingSnapshots[0]
	graphs := map[string]int{graphA.DOT: 1}
	edit := func(name string, id int) {
		t.Helper()
		require.NoError(t, os.WriteFile(app, []byte(fmt.Sprintf("import './%s';\n", name)), 0o644))
		graph, err := buildGraph(desc.Path, opts, formatter)
		require.NoError(t, err)
		require.NotContains(t, graphs, graph)
		graphs[graph] = id
	}

	for _, operation := range operations {
		switch operation {
		case "fail":
			exit <- errors.New("injected watcher failure")
		case "closeStream":
			exit <- nil
		case "edit":
			edit("b", 2)
		case "editAgain":
			edit("c", 3)
			events <- fsnotify.Event{Name: app, Op: fsnotify.Write}
		case "quiet":
			time.Sleep(debounceInterval)
		case "removeWorktree":
			runGit(t, repo, "worktree", "remove", "--force", desc.Path)
		case "reconcile":
			s.reconcileWorktrees(ctx)
		default:
			t.Fatalf("unknown model operation %q", operation)
		}
		synctest.Wait()
	}

	payload := supervisorModelPayload(t, b)
	tab := "missing"
	for _, tree := range payload.Worktrees {
		if tree.ID == desc.ID {
			tab = "frozen"
			if tree.Active {
				tab = "active"
			}
		}
	}

	var working, archived []protocol.GraphSnapshot
	for _, snapshot := range payload.WorkingSnapshots {
		if snapshot.WorktreeID == desc.ID {
			working = append(working, snapshot)
		}
	}
	for _, collection := range payload.PastCollections {
		if collection.WorktreeID == desc.ID {
			archived = append(archived, collection.Snapshots...)
		}
	}
	history := append(archived, working...)
	require.NotEmpty(t, history)
	require.Equal(t, graphA, history[0])
	latest := history[len(history)-1].DOT
	require.Equal(t, expected, fmt.Sprintf("(starts = %d, working = %d, archived = %d, tab = %s, latest = %d)",
		starts, len(working), len(archived), tab, graphs[latest]))
}

func supervisorModelPayload(t *testing.T, b *broker) protocol.GraphStreamPayload {
	t.Helper()
	ch := b.subscribe()
	defer b.unsubscribe(ch)
	require.Len(t, ch, 1)
	return <-ch
}
