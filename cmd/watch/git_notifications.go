package watch

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/fsnotify/fsnotify"
)

func gitPathChanged(event fsnotify.Event) bool {
	return event.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Remove|fsnotify.Rename) != 0
}

func isWorktreeGitEvent(gitDir string, event fsnotify.Event) bool {
	if !gitPathChanged(event) || filepath.Dir(event.Name) != gitDir {
		return false
	}
	name := filepath.Base(event.Name)
	return name == "HEAD" || name == "index"
}

// watchGitMetadata owns shared Git metadata watches and the worktree registry.
// Individual source watchers monitor the index and HEAD of linked worktrees.
func watchGitMetadata(ctx context.Context, commonDir string, ready, changed chan<- struct{}, notify func(worktreeID, ref string, urgent bool)) error {
	closeReady := func() {
		if ready != nil {
			close(ready)
			ready = nil
		}
	}
	defer closeReady()

	worktreesDir := filepath.Join(commonDir, "worktrees")
	if err := os.MkdirAll(worktreesDir, 0o755); err != nil {
		return fmt.Errorf("ensure worktrees dir: %w", err)
	}

	watcher, err := fsnotify.NewWatcher()
	if err != nil {
		return fmt.Errorf("meta-watcher create: %w", err)
	}
	defer watcher.Close()

	watchDir := func(path string) {
		if err := watcher.Add(path); err != nil && !isMissingPath(err) {
			slog.Debug("watch Git metadata directory", "path", path, "error", err)
		}
	}
	watchHeads := func(root string) {
		_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				watchDir(path)
			}
			return nil
		})
	}

	refsDir := filepath.Join(commonDir, "refs")
	headsDir := filepath.Join(refsDir, "heads")
	reftableDir := filepath.Join(commonDir, "reftable")
	refresh := func() {
		for _, dir := range []string{commonDir, worktreesDir, refsDir, reftableDir} {
			watchDir(dir)
		}
		watchHeads(headsDir)
	}
	refresh()
	closeReady()

	for {
		select {
		case <-ctx.Done():
			return nil
		case event, ok := <-watcher.Events:
			if !ok {
				return nil
			}
			if !gitPathChanged(event) || strings.HasSuffix(event.Name, ".lock") {
				continue
			}
			switch {
			case event.Name == worktreesDir || filepath.Dir(event.Name) == worktreesDir:
				if event.Name == worktreesDir && event.Has(fsnotify.Create) {
					watchDir(worktreesDir)
				}
				signalWatchCheck(changed)
			case isWorktreeGitEvent(commonDir, event):
				notify(mainWorktreeID, "", false)
			case event.Name == filepath.Join(commonDir, "packed-refs") ||
				event.Name == filepath.Join(reftableDir, "tables.list"):
				notify("", "", false)
			case event.Name == refsDir || event.Name == reftableDir:
				if event.Has(fsnotify.Create) {
					refresh()
				}
			case pathIsWithin(headsDir, event.Name):
				if event.Has(fsnotify.Create) && pathIsDirectory(event.Name) {
					watchHeads(event.Name)
				}
				ref, err := filepath.Rel(commonDir, event.Name)
				if err == nil {
					notify("", filepath.ToSlash(ref), false)
				}
			}
		case err, ok := <-watcher.Errors:
			if !ok {
				return nil
			}
			if errors.Is(err, fsnotify.ErrEventOverflow) {
				refresh()
				signalWatchCheck(changed)
				notify("", "", true)
			} else if !isMissingPath(err) {
				slog.Debug("watch Git metadata", "error", err)
			}
		}
	}
}

func pathIsDirectory(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func signalWatchCheck(ch chan<- struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}
