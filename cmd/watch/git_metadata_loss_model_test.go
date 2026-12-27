package watch

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/LegacyCodeHQ/clarity/cmd/show/formatters"
	"github.com/LegacyCodeHQ/clarity/vcs/git"
	"github.com/stretchr/testify/require"
)

func TestWatchWorktreeCleanupModel(t *testing.T) {
	for _, scenario := range []string{
		"cleanWorktreeRemovalFinishesWithoutErrors",
		"prunableWorktreeFinishesWithoutRepeatedErrors",
	} {
		t.Run(scenario, func(t *testing.T) {
			fixture := filepath.Join("testdata", "protocol", "snapshots", "git_metadata_loss", scenario+".snapshot")
			operations, expected := readWatchModelSnapshot(t, fixture, "observe")
			synctest.Test(t, func(t *testing.T) {
				replayWorktreeCleanup(t, operations, expected)
			})
		})
	}
}

func replayWorktreeCleanup(t *testing.T, operations []string, expected string) {
	t.Helper()
	repo := t.TempDir()
	initGitRepo(t, repo)
	linked := filepath.Join(t.TempDir(), "linked")
	runGit(t, repo, "worktree", "add", "-b", "cleanup", linked)

	descriptors, err := planInitialWorktrees(repo)
	require.NoError(t, err)
	require.Len(t, descriptors, 2)
	desc := descriptors[1]
	require.NoError(t, os.WriteFile(filepath.Join(desc.Path, "app.ts"), []byte("export const value = 1;\n"), 0o644))
	formatter, err := formatters.NewFormatter("dot")
	require.NoError(t, err)
	b := newBroker()
	s := &supervisor{
		b:         b,
		opts:      &watchOptions{},
		formatter: formatter,
		rootPath:  descriptors[0].Path,
		watchers:  make(map[string]*worktreeWatch),
		watch: func(ctx context.Context, id, path string, opts *watchOptions, b *broker, formatter formatters.Formatter, seedRetry <-chan struct{}) error {
			if id == mainWorktreeID {
				<-ctx.Done()
				return nil
			}
			return runWatchLoop(ctx, id, path, opts, b, formatter, watchNotifications{
				seedRetry: seedRetry,
				matchesWorktree: func() bool {
					return currentWorktreeMatches(path, id)
				},
			})
		},
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var originalGraph string
	var prunable bool
	stderr := captureStderr(t, func() {
		s.spawnWatcher(ctx, desc)
		synctest.Wait()
		working := supervisorModelPayload(t, b).WorkingSnapshots
		require.Len(t, working, 1)
		originalGraph = working[0].DOT

		for _, operation := range operations {
			switch operation {
			case "removeGitPointer":
				prunable = true
				require.NoError(t, os.Rename(filepath.Join(desc.Path, ".git"), filepath.Join(filepath.Dir(desc.Path), "saved-git-pointer")))
				require.DirExists(t, desc.Path)
				_, err := git.GetRepositoryPollState(desc.Path)
				require.ErrorContains(t, err, "not a git repository")
				cmd := exec.CommandContext(ctx, "git", "worktree", "list", "--porcelain")
				cmd.Dir = repo
				listing, err := cmd.Output()
				require.NoError(t, err)
				require.Contains(t, string(listing), "worktree "+desc.Path+"\n")
				require.Contains(t, string(listing), "\nprunable ")
			case "removeCheckout":
				runGit(t, repo, "worktree", "remove", "--force", desc.Path)
				require.NoDirExists(t, desc.Path)
			case "poll":
				time.Sleep(gitStatePollInterval)
			case "reconcile":
				s.reconcileWorktrees(ctx)
			default:
				t.Fatalf("unknown model operation %q", operation)
			}
			synctest.Wait()
		}
		cancel()
		synctest.Wait()
	})

	tab := "missing"
	payload := supervisorModelPayload(t, b)
	for _, tree := range payload.Worktrees {
		if tree.ID == desc.ID {
			tab = "finished"
			if tree.Active {
				tab = "active"
			}
		}
	}
	actual := fmt.Sprintf("(tab = %s, gitErrors = %d, reconcileErrors = %d)", tab,
		strings.Count(stderr, "git state read error:"), strings.Count(stderr, "identify linked worktree "))
	require.Equal(t, expected, actual, "Watch stderr:\n%s", stderr)
	require.Empty(t, payload.WorkingSnapshots)
	require.Len(t, payload.PastCollections, 1)
	require.Len(t, payload.PastCollections[0].Snapshots, 1)
	require.Equal(t, originalGraph, payload.PastCollections[0].Snapshots[0].DOT)

	if prunable {
		worktrees, err := git.ListWorktrees(repo)
		require.NoError(t, err)
		require.Len(t, worktrees, 2, "Watch must leave Git's registry intact")
		require.True(t, worktrees[1].Prunable)
		require.DirExists(t, desc.Path)

		startup := captureStderr(t, func() {
			descriptors, err := planInitialWorktrees(repo)
			require.NoError(t, err)
			require.Len(t, descriptors, 1, "Watch must skip a stale checkout at startup")
			require.Equal(t, mainWorktreeID, descriptors[0].ID)
		})
		require.Empty(t, startup)
	}
}
