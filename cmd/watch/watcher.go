package watch

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/LegacyCodeHQ/clarity/cmd/show/formatters"
	"github.com/LegacyCodeHQ/clarity/cmd/watch/store"
	"github.com/LegacyCodeHQ/clarity/depgraph/registry"
	"github.com/LegacyCodeHQ/clarity/vcs/git"
	"github.com/fsnotify/fsnotify"
)

const debounceInterval = 300 * time.Millisecond
const gitStatePollInterval = 500 * time.Millisecond

func watchAndRebuild(ctx context.Context, worktreeID, worktreePath string, opts *watchOptions, b *broker, formatter formatters.Formatter, seedRetry <-chan struct{}) error {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return fmt.Errorf("failed to create file watcher: %w", err)
	}
	defer watcher.Close()

	if err := addWatchDirs(watcher, worktreePath); err != nil {
		return fmt.Errorf("failed to watch directories: %w", err)
	}

	return runWatchLoop(ctx, worktreeID, worktreePath, opts, b, formatter, watchNotifications{
		events:    watcher.Events,
		errors:    watcher.Errors,
		add:       watcher.Add,
		seedRetry: seedRetry,
		matchesWorktree: func() bool {
			return currentWorktreeMatches(worktreePath, worktreeID)
		},
	})
}

type watchNotifications struct {
	events          <-chan fsnotify.Event
	errors          <-chan error
	add             watchDirAdder
	seedRetry       <-chan struct{}
	matchesWorktree func() bool
}

func runWatchLoop(ctx context.Context, worktreeID, worktreePath string, opts *watchOptions, b *broker, formatter formatters.Formatter, notifications watchNotifications) error {
	var debounceTimer *time.Timer
	var debounceC <-chan time.Time
	var restoreWatches bool
	var retryRebuild bool
	// armDebounce defers a rebuild until debounceInterval has passed with no
	// further relevant activity. Filesystem events, overflow recovery, and Git
	// polling share this timer so a burst schedules one rebuild after the
	// tree goes quiet.
	armDebounce := func() {
		if debounceTimer == nil {
			debounceTimer = time.NewTimer(debounceInterval)
			debounceC = debounceTimer.C
		} else {
			stopAndDrainTimer(debounceTimer)
			debounceTimer.Reset(debounceInterval)
		}
	}
	lastHEAD := b.worktreeHEAD(worktreeID)
	observeHEAD := func(head git.HEADState) error {
		if err := b.observeWorktreeHEAD(worktreeID, worktreePath, lastHEAD, head); err != nil {
			return err
		}
		lastHEAD = head
		return nil
	}
	lastGitState, err := git.GetRepositoryState(worktreePath)
	if err == nil {
		if notifications.matchesWorktree != nil && !notifications.matchesWorktree() {
			return nil
		}
		err = observeHEAD(lastGitState.HEAD)
	}
	if err != nil {
		if finishWorktreeIfRemoved(worktreeID, worktreePath, b) {
			return nil
		}
		fmt.Fprintf(os.Stderr, "git state read error: %v\n", err)
	}
	sampleDirtySources := func(state git.RepositoryState) sourceFingerprint {
		fingerprint, err := fingerprintDirtySources(worktreePath, state)
		if err != nil {
			fmt.Fprintf(os.Stderr, "dirty source read error: %v\n", err)
		}
		return fingerprint
	}
	lastDirtySources := sampleDirtySources(lastGitState)
	confirmGraphHEAD := func() bool {
		if notifications.matchesWorktree != nil && !notifications.matchesWorktree() {
			return false
		}
		head, err := git.GetHEADState(worktreePath)
		if err == nil && head == lastHEAD {
			return true
		}
		if err == nil {
			err = observeHEAD(head)
		}
		if err != nil {
			if !finishWorktreeIfRemoved(worktreeID, worktreePath, b) {
				fmt.Fprintf(os.Stderr, "git HEAD check before graph update failed: %v\n", err)
			}
			// A successful poll must retry even if Git status is unchanged.
			lastGitState = git.RepositoryState{}
			return false
		}
		// HEAD may have changed during graph construction. Start over at the
		// new boundary before publishing or clearing the working set.
		armDebounce()
		return false
	}
	gitStateTicker := time.NewTicker(gitStatePollInterval)
	defer gitStateTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			if debounceTimer != nil {
				stopAndDrainTimer(debounceTimer)
			}
			return nil

		case <-notifications.seedRetry:
			retryRebuild = true

		case event, ok := <-notifications.events:
			if !ok {
				return nil
			}

			// Directory create events generally have no supported source-file
			// extension, but they still need a watch so later file creation is
			// observed. Re-evaluating Git ignores here also covers generated
			// directories that appear after startup.
			if event.Has(fsnotify.Create) {
				if err := addIfDirectory(notifications.add, event.Name); err != nil {
					// A directory can vanish between the Create event and
					// this inspection — e.g. an editor's transient
					// atomic-save scratch directory (Xcode/SwiftFormat's
					// "(A Document Being Saved By swift-format)"). That
					// race is benign and shouldn't be reported.
					if !isMissingPath(err) {
						fmt.Fprintf(os.Stderr, "failed to watch created directory: %v\n", err)
					}
				}
			}

			if !isRelevantChange(event) {
				continue
			}

			armDebounce()

		case err, ok := <-notifications.errors:
			if !ok {
				return nil
			}
			// kqueue (macOS) reports a removed or replaced watched directory as
			// an ENOENT error rather than a Remove event. It is benign: the path
			// is already gone and its watch is self-pruned, so don't spam stderr.
			if isMissingPath(err) {
				slog.Debug("watched path removed", "error", err)
				continue
			}
			fmt.Fprintf(os.Stderr, "watcher error: %v\n", err)
			if errors.Is(err, fsnotify.ErrEventOverflow) {
				// Lost events can hide writes from the Git poll and leave
				// newly created directories unwatched.
				restoreWatches = true
				armDebounce()
			}

		case <-gitStateTicker.C:
			// Teardown backstop: if the worktree directory has vanished (its
			// `git worktree remove` REMOVE event may have been coalesced/dropped
			// by fsnotify during a batch removal), stop polling git against the
			// dead path and flip the tab to a finished, closable record. This is
			// independent of the meta-watcher, which is the main trigger.
			if !pathExists(worktreePath) {
				b.markWorktreeFinished(worktreeID)
				return nil
			}
			if notifications.matchesWorktree != nil && !notifications.matchesWorktree() {
				return nil
			}
			state, err := git.GetRepositoryState(worktreePath)
			if err != nil {
				if finishWorktreeIfRemoved(worktreeID, worktreePath, b) {
					return nil
				}
				fmt.Fprintf(os.Stderr, "git state read error: %v\n", err)
				continue
			}
			dirtySources := sampleDirtySources(state)
			if state == lastGitState && state.HEAD == lastHEAD && dirtySources == lastDirtySources {
				// A file can return with the same contents sampled before a failed rebuild.
				if retryRebuild && debounceTimer == nil {
					armDebounce()
				}
				continue
			}
			if err := observeHEAD(state.HEAD); err != nil {
				if finishWorktreeIfRemoved(worktreeID, worktreePath, b) {
					return nil
				}
				fmt.Fprintf(os.Stderr, "git commit history read error: %v\n", err)
				continue
			}
			lastGitState = state
			lastDirtySources = dirtySources
			// Defer to the debounce timer rather than rebuilding immediately:
			// a state change detected mid-burst (a refactor, a codegen regen)
			// otherwise samples whatever half-written state the tree is in
			// at this exact poll tick.
			armDebounce()

		case <-debounceC:
			// Drop the fired timer before rebuilding so an observed HEAD
			// change can schedule a fresh pass.
			debounceC = nil
			debounceTimer = nil
			if restoreWatches {
				restoreWatches = false
				if err := addWatchDirsWithAdder(worktreePath, notifications.add); err != nil && !isMissingPath(err) {
					fmt.Fprintf(os.Stderr, "failed to restore directory watches: %v\n", err)
				}
			}
			retryRebuild = publishCurrentGraphWhen(worktreeID, worktreePath, opts, b, formatter, confirmGraphHEAD)
		}
	}
}

func stopAndDrainTimer(timer *time.Timer) {
	if timer == nil {
		return
	}
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
}

func publishCurrentGraph(worktreeID, worktreePath string, opts *watchOptions, b *broker, formatter formatters.Formatter) {
	publishCurrentGraphWhen(worktreeID, worktreePath, opts, b, formatter, nil)
}

// publishCurrentGraphWhen reports whether the watcher should retry a missing source on the next poll.
func publishCurrentGraphWhen(worktreeID, worktreePath string, opts *watchOptions, b *broker, formatter formatters.Formatter, confirmUpdate func() bool) bool {
	if finishWorktreeIfRemoved(worktreeID, worktreePath, b) {
		return false
	}
	if isLinkedWorktreeTeardownSnapshot(worktreePath) {
		b.markWorktreeFinished(worktreeID)
		return false
	}

	var evidence store.CommitEvidence
	if _, _, persists := b.dbStoreAndProjectLocked(); persists {
		evidence = captureCommitEvidence(worktreePath)
	}
	dot, err := buildGraph(worktreePath, opts, formatter)
	clean := errors.Is(err, errNoUncommittedChanges)
	if err != nil && !clean {
		if finishWorktreeIfRemoved(worktreeID, worktreePath, b) {
			return false
		}
		// A rebuild can lose an individual file while an editor replaces it or
		// git worktree removal is still deleting the directory tree.
		if errors.Is(err, fs.ErrNotExist) {
			return true
		}
		fmt.Fprintf(os.Stderr, "graph rebuild error: %v\n", err)
		return false
	}
	// A source change during graph construction makes the evidence ambiguous.
	if !clean && evidence.Fingerprint != "" && evidence != captureCommitEvidence(worktreePath) {
		evidence = store.CommitEvidence{}
	}
	if confirmUpdate != nil && !confirmUpdate() {
		return false
	}
	if clean {
		b.setChangedFiles(worktreeID, 0)
		b.clearWorkingSet(worktreeID)
		if errors.Is(err, errCleanWorktree) {
			b.reconcileCleanSessions(worktreeID, worktreePath)
		}
		return false
	}
	if changed, countErr := countUncommittedFiles(worktreePath); countErr == nil {
		b.setChangedFiles(worktreeID, changed)
	}
	b.publishWithCommitEvidence(worktreeID, worktreePath, dot, evidence)
	return false
}

func captureCommitEvidence(path string) store.CommitEvidence {
	state, err := git.GetRepositoryState(path)
	if err != nil || state.HEAD.Ref == "" {
		return store.CommitEvidence{}
	}
	fingerprint, err := git.WorktreeChangeFingerprint(path, state)
	if err != nil || fingerprint == "" {
		return store.CommitEvidence{}
	}
	return store.CommitEvidence{Ref: state.HEAD.Ref, BaseCommit: state.HEAD.Commit, Fingerprint: fingerprint}
}

func finishWorktreeIfRemoved(worktreeID, worktreePath string, b *broker) bool {
	if pathExists(worktreePath) {
		return false
	}
	b.markWorktreeFinished(worktreeID)
	return true
}

func isLinkedWorktreeTeardownSnapshot(worktreePath string) bool {
	if !pathExists(worktreePath) {
		return false
	}

	kind, err := git.WorktreeKindFor(worktreePath)
	if err != nil || kind == git.WorktreeKindMain {
		return false
	}

	nonDeletedChanges, err := git.GetUncommittedFiles(worktreePath)
	if err != nil || len(nonDeletedChanges) > 0 {
		return false
	}

	deletedFiles, err := git.GetUncommittedDeletedFiles(worktreePath)
	if err != nil || len(deletedFiles) == 0 {
		return false
	}

	trackedFiles, err := git.ListTrackedFiles(worktreePath)
	if err != nil {
		return false
	}

	trackedSource := supportedPathSet(trackedFiles)
	if len(trackedSource) == 0 {
		return false
	}
	deletedSource := supportedPathSet(deletedFiles)

	return samePathSet(trackedSource, deletedSource)
}

func supportedPathSet(paths []string) map[string]bool {
	set := make(map[string]bool)
	for _, path := range paths {
		if registry.IsSupportedLanguageExtension(filepath.Ext(path)) {
			set[filepath.Clean(path)] = true
		}
	}
	return set
}

func samePathSet(left, right map[string]bool) bool {
	if len(left) != len(right) {
		return false
	}
	for path := range left {
		if !right[path] {
			return false
		}
	}
	return true
}

func isRelevantChange(event fsnotify.Event) bool {
	if !event.Has(fsnotify.Write) && !event.Has(fsnotify.Create) &&
		!event.Has(fsnotify.Remove) && !event.Has(fsnotify.Rename) {
		return false
	}
	ext := filepath.Ext(event.Name)
	return registry.IsSupportedLanguageExtension(ext)
}

func addWatchDirs(watcher *fsnotify.Watcher, root string) error {
	return addWatchDirsWithAdder(root, watcher.Add)
}

type watchDirAdder func(path string) error

func addWatchDirsWithAdder(root string, add watchDirAdder) error {
	ignoredDirs, err := git.ListIgnoredDirectories(root)
	if err != nil {
		return fmt.Errorf("load Git ignored directories: %w", err)
	}
	ignored := make(map[string]bool, len(ignoredDirs))
	for _, path := range ignoredDirs {
		ignored[normalizeWatchPath(path)] = true
	}

	return filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			if isMissingPath(err) && path != root {
				return nil
			}
			return err
		}
		isDir := d.IsDir()
		if d.Type()&os.ModeSymlink != 0 {
			info, err := os.Stat(path)
			if err != nil {
				if isMissingPath(err) {
					return nil
				}
				return err
			}
			isDir = info.IsDir()
		}
		if isDir {
			if skippedDirs[d.Name()] || ignored[normalizeWatchPath(path)] {
				return filepath.SkipDir
			}
			if err := add(path); err != nil {
				if isMissingPath(err) {
					return nil
				}
				return err
			}
		}
		return nil
	})
}

func normalizeWatchPath(path string) string {
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return filepath.Clean(resolved)
	}
	absolute, err := filepath.Abs(path)
	if err == nil {
		return filepath.Clean(absolute)
	}
	return filepath.Clean(path)
}

func isMissingPath(err error) bool {
	return os.IsNotExist(err) || errors.Is(err, fs.ErrNotExist)
}

// pathExists reports whether a filesystem path is currently present. A watcher
// uses it to detect that its worktree directory was removed so it can tear
// itself down instead of polling git against a dead path.
func pathExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func addIfDirectory(add watchDirAdder, path string) error {
	info, err := os.Stat(path)
	if err != nil {
		if isMissingPath(err) {
			return nil
		}
		return err
	}
	if info.IsDir() {
		return addWatchDirsWithAdder(path, add)
	}
	return nil
}
