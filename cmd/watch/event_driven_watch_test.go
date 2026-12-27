package watch

import (
	"context"
	"os"
	"os/exec"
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

func TestWatchIdleDoesNotPollEveryHalfSecond(t *testing.T) {
	dir := t.TempDir()
	initGitRepo(t, dir)
	trace := filepath.Join(t.TempDir(), "git.jsonl")
	t.Setenv("GIT_TRACE2_EVENT", trace)
	formatter, err := formatters.NewFormatter("dot")
	require.NoError(t, err)
	b := newMainWorktreeBroker(dir)

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan error, 1)
		go func() {
			done <- runWatchLoop(ctx, mainWorktreeID, dir, &watchOptions{}, b, formatter, watchNotifications{})
		}()
		synctest.Wait()
		initial := pollStatusCalls(t, trace)
		require.Positive(t, initial)
		time.Sleep(time.Second)
		synctest.Wait()
		require.Equal(t, initial, pollStatusCalls(t, trace), "idle Watch should wait for the longer fallback")
		time.Sleep(gitStatePollInterval - time.Second)
		synctest.Wait()
		require.Equal(t, initial+1, pollStatusCalls(t, trace), "the silent-change fallback must still run")
		cancel()
		require.NoError(t, <-done)
	})
}

func pollStatusCalls(t *testing.T, trace string) int {
	t.Helper()
	raw, err := os.ReadFile(trace)
	require.NoError(t, err)
	return strings.Count(string(raw), `"status","--porcelain=v2"`)
}

func TestWatchOverflowChecksBeforeDebounce(t *testing.T) {
	dir := t.TempDir()
	initGitRepo(t, dir)
	trace := filepath.Join(t.TempDir(), "git.jsonl")
	t.Setenv("GIT_TRACE2_EVENT", trace)
	formatter, err := formatters.NewFormatter("dot")
	require.NoError(t, err)
	b := newMainWorktreeBroker(dir)

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		errs := make(chan error)
		done := make(chan error, 1)
		go func() {
			done <- runWatchLoop(ctx, mainWorktreeID, dir, &watchOptions{}, b, formatter, watchNotifications{errors: errs})
		}()
		synctest.Wait()
		initial := pollStatusCalls(t, trace)
		errs <- fsnotify.ErrEventOverflow
		synctest.Wait()
		require.Equal(t, initial+1, pollStatusCalls(t, trace), "overflow must start a check without advancing the clock")
		cancel()
		require.NoError(t, <-done)
	})
}

func TestWatchCoalescesChecksWaitingForRepositorySlot(t *testing.T) {
	main, linked := t.TempDir(), t.TempDir()
	initGitRepo(t, main)
	initGitRepo(t, linked)
	trace := filepath.Join(t.TempDir(), "git.jsonl")
	t.Setenv("GIT_TRACE2_EVENT", trace)

	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		slot := make(chan struct{}, 1)
		done := make(chan error, 2)
		mainEvents, linkedEvents := make(chan struct{}), make(chan struct{})
		for _, tree := range []struct {
			path   string
			events <-chan struct{}
		}{{main, mainEvents}, {linked, linkedEvents}} {
			formatter, err := formatters.NewFormatter("dot")
			require.NoError(t, err)
			b := newMainWorktreeBroker(tree.path)
			go func() {
				done <- runWatchLoop(ctx, mainWorktreeID, tree.path, &watchOptions{}, b, formatter, watchNotifications{
					gitChanges: tree.events,
					checkSlot:  slot,
				})
			}()
		}
		synctest.Wait()
		initial := pollStatusCalls(t, trace)
		require.Equal(t, 2, initial)

		slot <- struct{}{}
		mainEvents <- struct{}{}
		linkedEvents <- struct{}{}
		time.Sleep(debounceInterval)
		synctest.Wait()
		require.Equal(t, initial, pollStatusCalls(t, trace))

		linkedEvents <- struct{}{}
		synctest.Wait()
		<-slot
		synctest.Wait()
		require.Equal(t, initial+1, pollStatusCalls(t, trace), "the new linked event must restart its quiet period")
		time.Sleep(debounceInterval)
		synctest.Wait()
		require.Equal(t, initial+2, pollStatusCalls(t, trace), "each worktree gets one check")
		cancel()
		require.NoError(t, <-done)
		require.NoError(t, <-done)
	})
}

func TestWatchGitMetadataChecksLinkedWorktreeBeforeFallback(t *testing.T) {
	main := t.TempDir()
	initGitRepo(t, main)
	require.NoError(t, os.WriteFile(filepath.Join(main, "app.ts"), []byte("import './old';\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(main, "old.ts"), []byte("export {};\n"), 0o644))
	runGit(t, main, "add", ".")
	runGit(t, main, "commit", "-m", "seed imports")
	linked := filepath.Join(t.TempDir(), "linked")
	runGit(t, main, "worktree", "add", "-b", "topic/linked", linked)
	linked = normalizeWatchPath(linked)
	linkedID, err := linkedWorktreeID(linked)
	require.NoError(t, err)
	require.NoError(t, os.Rename(filepath.Join(linked, "old.ts"), filepath.Join(linked, "moved.ts")))
	require.NoError(t, os.WriteFile(filepath.Join(linked, "app.ts"), []byte("import './moved';\n"), 0o644))

	formatter, err := formatters.NewFormatter("dot")
	require.NoError(t, err)
	b := newBroker()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runSupervisor(ctx, main, &watchOptions{}, b, formatter) }()
	t.Cleanup(func() {
		cancel()
		require.NoError(t, <-done)
	})

	contains := func(label string) bool {
		b.mu.Lock()
		defer b.mu.Unlock()
		state := b.worktreeStates[linkedID]
		if state == nil || len(state.history) == 0 {
			return false
		}
		return strings.Contains(state.history[len(state.history)-1].DOT, label)
	}
	require.Eventually(t, func() bool { return contains("🗑️ old.ts") }, 2*time.Second, 20*time.Millisecond)
	runGit(t, linked, "add", "-A")
	require.Eventually(t, func() bool { return contains("✏️ moved.ts") }, 2*time.Second, 20*time.Millisecond,
		"staging alone must update the graph before the linked worktree's fallback")

	head, err := git.GetHEADSignature(linked)
	require.NoError(t, err)
	cmd := exec.CommandContext(t.Context(), "git", "commit-tree", "HEAD^{tree}", "-p", head, "-m", "ref-only commit")
	cmd.Dir = linked
	raw, err := cmd.Output()
	require.NoError(t, err)
	commit := strings.TrimSpace(string(raw))
	runGit(t, main, "update-ref", "refs/heads/topic/linked", commit)
	require.Eventually(t, func() bool { return b.worktreeHEAD(linkedID).Commit == commit }, 2*time.Second, 20*time.Millisecond,
		"changing a shared ref must reach the checked-out linked worktree")
}
