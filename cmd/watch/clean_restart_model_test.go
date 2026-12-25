package watch

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LegacyCodeHQ/clarity/cmd/show/formatters"
	"github.com/LegacyCodeHQ/clarity/cmd/watch/protocol"
	"github.com/stretchr/testify/require"
)

func TestWatchCleanRestartModel(t *testing.T) {
	fixtures, err := filepath.Glob("testdata/protocol/snapshots/clean_restart/*.snapshot")
	require.NoError(t, err)
	require.NotEmpty(t, fixtures)
	for _, fixture := range fixtures {
		t.Run(strings.TrimSuffix(filepath.Base(fixture), ".snapshot"), func(t *testing.T) {
			operations, expected := readWatchModelSnapshot(t, fixture, "observe")
			replayCleanRestart(t, operations, expected)
		})
	}
}

func replayCleanRestart(t *testing.T, operations []string, expected string) {
	t.Helper()
	dir := t.TempDir()
	initGitRepo(t, dir)
	db := openPersistenceTestDB(t)
	formatter, err := formatters.NewFormatter("dot")
	require.NoError(t, err)
	opts := &watchOptions{}

	attach := func() *broker {
		b, _ := attachBroker(t, db)
		b.registerWorktree(protocol.WorktreeDescriptor{ID: mainWorktreeID, Path: dir, Kind: protocol.WorktreeKindMain, Active: true})
		return b
	}
	b := attach()
	var original protocol.PersistedSessionDetail
	for _, op := range operations {
		switch op {
		case "edit":
			require.NoError(t, os.WriteFile(filepath.Join(dir, "app.ts"), []byte("export const saved = 1;\n"), 0o644))
			// These fixtures exercise sessions saved without offline commit evidence.
			graph, err := buildGraph(dir, opts, formatter)
			require.NoError(t, err)
			b.publish(mainWorktreeID, graph)
			list := readRestartSessionList(t, b, dir)
			require.Len(t, list, 1)
			require.Nil(t, list[0].ClosedAt)
			readRestartRoute(t, b, dir, sessionPath(list[0].ID), &original)
			require.Len(t, original.Snapshots, 1)
		case "stop":
			b = nil
		case "commitOffline":
			require.Nil(t, b)
			runGit(t, dir, "add", "app.ts")
			runGit(t, dir, "commit", "-m", "commit while watch is offline")
			_, err := buildGraph(dir, opts, formatter)
			require.ErrorIs(t, err, errNoUncommittedChanges)
		case "seed":
			if b == nil {
				b = attach()
				list := readRestartSessionList(t, b, dir)
				require.Len(t, list, 1)
				require.Nil(t, list[0].ClosedAt)
			}
			publishCurrentGraph(mainWorktreeID, dir, opts, b, formatter)
		default:
			t.Fatalf("unknown operation %q", op)
		}
	}

	ch := b.subscribe()
	defer b.unsubscribe(ch)
	require.Len(t, ch, 1)
	graph := <-ch
	list := readRestartSessionList(t, b, dir)
	disposition, saved := "none", 0
	if original.ID != 0 {
		var recovered protocol.PersistedSessionDetail
		readRestartRoute(t, b, dir, sessionPath(original.ID), &recovered)
		require.Equal(t, original.Snapshots, recovered.Snapshots)
		require.Empty(t, recovered.Commits)
		saved = len(recovered.Snapshots)
		disposition = "open"
		if recovered.ClosedAt != nil {
			disposition = recovered.ClosedReason
		}
	}
	actual := fmt.Sprintf("(sessions = %d, saved = %d, live = %d, disposition = %s)", len(list), saved, len(graph.WorkingSnapshots), disposition)
	require.Equal(t, expected, actual)
	if disposition == "stale" {
		require.Equal(t, uint64(1), graph.SessionListRevision)
	} else {
		require.Zero(t, graph.SessionListRevision)
	}
}

func readRestartSessionList(t *testing.T, b *broker, dir string) []protocol.PersistedSessionSummary {
	t.Helper()
	var list []protocol.PersistedSessionSummary
	readRestartRoute(t, b, dir, "/sessions", &list)
	return list
}

func readRestartRoute(t *testing.T, b *broker, dir, path string, out any) {
	t.Helper()
	w := httptest.NewRecorder()
	newServer(b, 0, dir).Handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	require.Equal(t, http.StatusOK, w.Code)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), out))
}
