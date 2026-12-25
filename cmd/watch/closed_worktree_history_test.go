package watch

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/LegacyCodeHQ/clarity/cmd/show/formatters"
	"github.com/LegacyCodeHQ/clarity/cmd/watch/protocol"
	"github.com/stretchr/testify/require"
)

func TestClosedWorktreeHistoryRemainsAvailable(t *testing.T) {
	repo := t.TempDir()
	initGitRepo(t, repo)
	for _, name := range []string{"app.ts", "a.ts", "b.ts"} {
		require.NoError(t, os.WriteFile(filepath.Join(repo, name), []byte("export {};\n"), 0o644))
	}
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-m", "seed graphs")
	path := filepath.Join(t.TempDir(), "linked")
	runGit(t, repo, "worktree", "add", "-b", "feature-review", path)
	id, err := linkedWorktreeID(path)
	require.NoError(t, err)

	b, _ := newPersistedBroker(t)
	b.registerWorktree(protocol.WorktreeDescriptor{
		ID: id, Path: path, Label: "feature-review", Kind: protocol.WorktreeKindLinked, Active: true,
	})
	formatter, err := formatters.NewFormatter("dot")
	require.NoError(t, err)
	opts := &watchOptions{reach: watchReachDown, depthLevel: 1, noStats: true}
	var sources []string
	for _, edit := range []string{"import './a';\n", "import './b';\n"} {
		require.NoError(t, os.WriteFile(filepath.Join(path, "app.ts"), []byte(edit), 0o644))
		publishCurrentGraph(id, path, opts, b, formatter)
		working := resumedArchivePayload(t, b).WorkingSnapshots
		require.NotEmpty(t, working)
		sources = append(sources, working[len(working)-1].DOT)
	}
	require.NotEqual(t, sources[0], sources[1])
	attachedCatalog := readRestartSessionList(t, b, repo)
	require.Len(t, attachedCatalog, 1)
	require.Nil(t, attachedCatalog[0].ClosedAt)
	initialRevision := resumedArchivePayload(t, b).SessionListRevision

	runGit(t, repo, "worktree", "remove", "--force", path)
	publishCurrentGraph(id, path, opts, b, formatter)
	finished := resumedArchivePayload(t, b)
	require.Len(t, finished.PastCollections, 1)
	require.Equal(t, id, finished.PastCollections[0].WorktreeID)
	require.Greater(t, finished.SessionListRevision, initialRevision)

	w := httptest.NewRecorder()
	closePath := "/worktrees/" + url.PathEscape(id) + "/close"
	newServer(b, 0, repo).Handler.ServeHTTP(w, httptest.NewRequest(http.MethodPost, closePath, nil))
	require.Equal(t, http.StatusNoContent, w.Code)
	closed := resumedArchivePayload(t, b)
	require.Len(t, closed.Worktrees, 1)
	require.Equal(t, mainWorktreeID, closed.Worktrees[0].ID)
	require.Empty(t, closed.PastCollections)
	require.Greater(t, closed.SessionListRevision, finished.SessionListRevision)

	list := readRestartSessionList(t, b, repo)
	require.Len(t, list, 1)
	require.Equal(t, id, list[0].WorktreeID)
	require.Equal(t, "feature-review", list[0].WorktreeLabel)
	require.Equal(t, "worktree_removed", list[0].ClosedReason)
	var detail protocol.PersistedSessionDetail
	readRestartRoute(t, b, repo, sessionPath(list[0].ID), &detail)
	require.Equal(t, "feature-review", detail.WorktreeLabel)
	require.Len(t, detail.Snapshots, 2)
	require.Equal(t, sources[0], detail.Snapshots[0].Source)
	require.Equal(t, sources[1], detail.Snapshots[1].Source)
}
