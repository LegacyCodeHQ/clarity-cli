package watch

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/LegacyCodeHQ/clarity/vcs/git"
	"github.com/fsnotify/fsnotify"
)

// watchOwnership enforces worktree boundaries for existing and new watches.
// It serializes directory registration with ownership changes so a parent
// cannot re-add a nested checkout while reconciliation is removing its watches.
type watchOwnership struct {
	mu       sync.Mutex
	roots    []string
	watchers map[*fsnotify.Watcher]*watchDirectoryOwner
}

type watchDirectoryOwner struct {
	root   string
	nested []string
}

func (o *watchOwnership) track(watcher *fsnotify.Watcher, root string) watchDirAdder {
	root = normalizeWatchPath(root)
	o.mu.Lock()
	owner := &watchDirectoryOwner{root: root, nested: nestedWatchRoots(root, o.roots)}
	if o.watchers == nil {
		o.watchers = make(map[*fsnotify.Watcher]*watchDirectoryOwner)
	}
	o.watchers[watcher] = owner
	o.mu.Unlock()

	return func(path string) error {
		o.mu.Lock()
		defer o.mu.Unlock()
		return owner.add(watcher, path)
	}
}

func (o *watchOwnership) untrack(watcher *fsnotify.Watcher) {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.watchers, watcher)
}

func (o *watchOwnership) update(paths []string) {
	roots := make([]string, 0, len(paths))
	for _, path := range paths {
		roots = append(roots, normalizeWatchPath(path))
	}
	slices.Sort(roots)

	o.mu.Lock()
	defer o.mu.Unlock()
	if slices.Equal(o.roots, roots) {
		return
	}
	o.roots = roots
	for watcher, owner := range o.watchers {
		nested := nestedWatchRoots(owner.root, roots)
		if slices.Equal(owner.nested, nested) {
			continue
		}
		previous := owner.nested
		owner.nested = nested
		for _, path := range watcher.WatchList() {
			if !outsideWatchOwnership(path, nested) {
				continue
			}
			if err := watcher.Remove(path); err != nil && !errors.Is(err, fsnotify.ErrNonExistentWatch) && !isMissingPath(err) {
				slog.Warn("remove watch owned by a linked worktree", "path", path, "error", err)
			}
		}
		// A former checkout can still exist as an ordinary directory if its
		// worktree registration was removed without deleting the directory.
		for _, path := range previous {
			if !outsideWatchOwnership(path, nested) && pathExists(path) {
				err := walkWatchDirs(path, func(dir string) error { return owner.add(watcher, dir) })
				if err != nil && !isMissingPath(err) {
					slog.Warn("restore watches for a former worktree path", "path", path, "error", err)
				}
			}
		}
	}
}

func (owner *watchDirectoryOwner) add(watcher *fsnotify.Watcher, path string) error {
	if outsideWatchOwnership(path, owner.nested) {
		return filepath.SkipDir
	}
	return watcher.Add(path)
}

func nestedWatchRoots(owner string, roots []string) []string {
	var nested []string
	for _, root := range roots {
		if root != owner && pathIsWithin(owner, root) {
			nested = append(nested, root)
		}
	}
	return nested
}

func outsideWatchOwnership(path string, nested []string) bool {
	if len(nested) == 0 {
		return false
	}
	resolved := normalizeWatchPath(path)
	for _, root := range nested {
		if pathIsWithin(root, path) || (resolved != path && pathIsWithin(root, resolved)) {
			return true
		}
	}
	return false
}

func pathIsWithin(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && filepath.IsLocal(rel)
}

func addWatchDirs(watcher *fsnotify.Watcher, root string) error {
	return addWatchDirsWithAdder(root, watcher.Add)
}

type watchDirAdder func(path string) error

func addWatchDirsWithAdder(root string, add watchDirAdder) error {
	worktrees, err := git.ListWorktrees(root)
	if err != nil {
		return fmt.Errorf("load Git worktree boundaries: %w", err)
	}
	paths := make([]string, 0, len(worktrees))
	for _, worktree := range worktrees {
		paths = append(paths, normalizeWatchPath(worktree.Path))
	}
	boundaries := nestedWatchRoots(normalizeWatchPath(root), paths)
	return walkWatchDirs(root, func(path string) error {
		if outsideWatchOwnership(path, boundaries) {
			return filepath.SkipDir
		}
		return add(path)
	})
}

func walkWatchDirs(root string, add watchDirAdder) error {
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
				if err == filepath.SkipDir && !d.IsDir() {
					// WalkDir doesn't descend into directory symlinks.
					return nil
				}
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
		return walkWatchDirs(path, add)
	}
	return nil
}
