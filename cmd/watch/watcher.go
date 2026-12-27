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
const gitStatePollInterval = 5 * time.Second

func watchAndRebuild(ctx context.Context, worktreeID, worktreePath string, opts *watchOptions, b *broker, formatter formatters.Formatter, seedRetry <-chan struct{}, config watchRunConfig) error {
	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return fmt.Errorf("failed to create file watcher: %w", err)
	}
	defer watcher.Close()

	add := watcher.Add
	scan := addWatchDirsWithAdder
	if config.ownership != nil {
		add = config.ownership.track(watcher, worktreePath)
		defer config.ownership.untrack(watcher)
		scan = walkWatchDirs
	}
	if err := scan(worktreePath, add); err != nil {
		return fmt.Errorf("failed to watch directories: %w", err)
	}

	gitDir, err := git.GetGitDir(worktreePath)
	if err == nil {
		gitDir = normalizeWatchPath(gitDir)
		if gitDir != config.commonGitDir {
			err = watcher.Add(gitDir)
		}
	}
	if err != nil {
		slog.Debug("watch worktree Git metadata", "worktree", worktreePath, "error", err)
	}

	return runWatchLoop(ctx, worktreeID, worktreePath, opts, b, formatter, watchNotifications{
		events:        watcher.Events,
		errors:        watcher.Errors,
		add:           add,
		seedRetry:     seedRetry,
		gitDir:        gitDir,
		gitChanges:    config.gitChanges,
		gitOverflow:   config.gitOverflow,
		checkSlot:     config.checkSlot,
		fallbackDelay: config.fallbackDelay,
		matchesWorktree: func() bool {
			return currentWorktreeMatches(worktreePath, worktreeID)
		},
	})
}

type watchRunConfig struct {
	ownership     *watchOwnership
	commonGitDir  string
	gitChanges    <-chan struct{}
	gitOverflow   <-chan struct{}
	checkSlot     chan struct{}
	fallbackDelay time.Duration
}

type watchNotifications struct {
	events          <-chan fsnotify.Event
	errors          <-chan error
	add             watchDirAdder
	seedRetry       <-chan struct{}
	matchesWorktree func() bool
	gitDir          string
	gitChanges      <-chan struct{}
	gitOverflow     <-chan struct{}
	checkSlot       chan struct{}
	fallbackDelay   time.Duration
}

func runWatchLoop(ctx context.Context, worktreeID, worktreePath string, opts *watchOptions, b *broker, formatter formatters.Formatter, notifications watchNotifications) error {
	var debounceTimer *time.Timer
	var debounceC <-chan time.Time
	var restoreWatches bool
	var retryRebuild bool
	var rebuildNeeded bool
	var quietReached bool
	var sampleRequested bool

	checkSlot := notifications.checkSlot
	if checkSlot == nil {
		checkSlot = make(chan struct{}, 1)
	}
	// armDebounce defers a rebuild until debounceInterval has passed with no
	// further relevant activity. Filesystem events, overflow recovery, and Git
	// polling share this timer so a burst schedules one rebuild after the
	// tree goes quiet.
	armDebounce := func() {
		quietReached = false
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
	select {
	case checkSlot <- struct{}{}:
	case <-ctx.Done():
		return nil
	}

	lastGitState, err := git.GetRepositoryPollState(worktreePath)
	if err == nil {
		if notifications.matchesWorktree != nil && !notifications.matchesWorktree() {
			<-checkSlot
			return nil
		}
		err = observeHEAD(lastGitState.HEAD)
	}
	if err != nil {
		if finishWorktreeIfRemoved(worktreeID, worktreePath, b) {
			<-checkSlot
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
	<-checkSlot
	confirmGraphHEAD := func() bool {
		if ctx.Err() != nil || (notifications.matchesWorktree != nil && !notifications.matchesWorktree()) {
			return false
		}
		head, err := git.GetHEADState(worktreePath)
		if ctx.Err() != nil || (notifications.matchesWorktree != nil && !notifications.matchesWorktree()) {
			return false
		}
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
	delay := notifications.fallbackDelay
	if delay <= 0 {
		delay = gitStatePollInterval
	}
	nextFallback := time.Now().Add(delay)
	fallback := time.NewTimer(delay)
	defer fallback.Stop()

	check := func(publish bool) bool {
		if ctx.Err() != nil {
			return false
		}
		if !pathExists(worktreePath) {
			b.markWorktreeFinished(worktreeID)
			return false
		}
		if notifications.matchesWorktree != nil && !notifications.matchesWorktree() {
			return false
		}
		state, err := git.GetRepositoryPollState(worktreePath)
		if err != nil {
			if finishWorktreeIfRemoved(worktreeID, worktreePath, b) {
				return false
			}
			fmt.Fprintf(os.Stderr, "git state read error: %v\n", err)
			return true
		}
		dirtySources := sampleDirtySources(state)
		if ctx.Err() != nil || (notifications.matchesWorktree != nil && !notifications.matchesWorktree()) {
			return false
		}
		if state != lastGitState || state.HEAD != lastHEAD || dirtySources != lastDirtySources {
			if err := observeHEAD(state.HEAD); err != nil {
				if finishWorktreeIfRemoved(worktreeID, worktreePath, b) {
					return false
				}
				fmt.Fprintf(os.Stderr, "git commit history read error: %v\n", err)
				return true
			}
			lastGitState = state
			lastDirtySources = dirtySources
			rebuildNeeded = true
		}
		if !publish {
			if (rebuildNeeded || retryRebuild) && debounceTimer == nil {
				armDebounce()
			}
			return true
		}
		if restoreWatches {
			restoreWatches = false
			if err := walkWatchDirs(worktreePath, notifications.add); err != nil && !isMissingPath(err) {
				fmt.Fprintf(os.Stderr, "failed to restore directory watches: %v\n", err)
			}
		}
		if rebuildNeeded || retryRebuild {
			rebuildNeeded = false
			retryRebuild = publishCurrentGraphWhen(worktreeID, worktreePath, opts, b, formatter, confirmGraphHEAD)
		}
		return true
	}

	for {
		var ready chan struct{}
		if sampleRequested || quietReached {
			// Keep receiving events while a different worktree holds the slot.
			// A new event can move this worktree's debounce deadline.
			ready = checkSlot
		}
		select {
		case <-ctx.Done():
			if debounceTimer != nil {
				stopAndDrainTimer(debounceTimer)
			}
			return nil

		case <-notifications.seedRetry:
			retryRebuild = true

		case <-notifications.gitChanges:
			armDebounce()

		case <-notifications.gitOverflow:
			sampleRequested = true

		case event, ok := <-notifications.events:
			if !ok {
				return nil
			}

			if notifications.gitDir != "" && pathIsWithin(notifications.gitDir, event.Name) {
				if isWorktreeGitEvent(notifications.gitDir, event) {
					armDebounce()
				}
				continue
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

			rebuildNeeded = true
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
				rebuildNeeded = true
				sampleRequested = true
				armDebounce()
			}

		case <-fallback.C:
			now := time.Now()
			periods := now.Sub(nextFallback)/gitStatePollInterval + 1
			nextFallback = nextFallback.Add(periods * gitStatePollInterval)
			fallback.Reset(nextFallback.Sub(now))
			sampleRequested = true

		case <-debounceC:
			debounceC = nil
			debounceTimer = nil
			quietReached = true

		case ready <- struct{}{}:
			publish := quietReached
			quietReached = false
			sampleRequested = false
			keepWatching := check(publish)
			<-checkSlot
			if !keepWatching {
				return nil
			}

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
