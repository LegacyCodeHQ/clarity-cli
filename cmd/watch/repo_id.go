package watch

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/LegacyCodeHQ/clarity/vcs/git"
	"github.com/google/uuid"
)

const mainWorktreeID = "main"
const worktreeIDFile = "clarity-worktree-id"

// linkedWorktreeID keeps a token in Git's per-worktree directory, which Git
// removes with the worktree. A replacement cannot inherit the old token even
// when Git reuses both the checkout path and the administrative path.
func linkedWorktreeID(path string) (string, error) {
	marker, err := worktreeIDPath(path)
	if err != nil {
		return "", err
	}
	id, err := readWorktreeID(path, marker)
	if err == nil || !errors.Is(err, fs.ErrNotExist) {
		return id, err
	}
	gitDir, err := git.GetGitDir(path)
	if err != nil {
		return "", err
	}
	marker = filepath.Join(gitDir, worktreeIDFile)
	if id, err := readWorktreeID(path, marker); err == nil || !errors.Is(err, fs.ErrNotExist) {
		return id, err
	}
	// Watch holds the repository lock. Write the complete token before
	// installing it so an interrupted write cannot leave an empty marker.
	token, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(gitDir, ".clarity-worktree-id-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	_, writeErr := fmt.Fprintln(tmp, token)
	if err := errors.Join(writeErr, tmp.Close()); err != nil {
		return "", err
	}
	if err := os.Rename(tmp.Name(), marker); err != nil {
		return "", err
	}
	return formatLinkedWorktreeID(path, token), nil
}

func worktreeIDPath(path string) (string, error) {
	data, err := os.ReadFile(filepath.Join(path, ".git"))
	if err != nil {
		return "", err
	}
	dir, ok := strings.CutPrefix(strings.TrimRight(string(data), "\r\n"), "gitdir: ")
	if !ok || dir == "" {
		return "", fmt.Errorf("invalid linked worktree gitdir at %s", path)
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(path, dir)
	}
	return filepath.Join(dir, worktreeIDFile), nil
}

func readWorktreeID(path, marker string) (string, error) {
	data, err := os.ReadFile(marker)
	if err != nil {
		return "", err
	}
	token, err := uuid.Parse(strings.TrimSpace(string(data)))
	if err != nil {
		return "", fmt.Errorf("invalid worktree identity in %s: %w", marker, err)
	}
	return formatLinkedWorktreeID(path, token), nil
}

func formatLinkedWorktreeID(path string, token uuid.UUID) string {
	sum := sha256.Sum256([]byte(filepath.Clean(path)))
	return "wt-" + hex.EncodeToString(sum[:4]) + "-" + token.String()
}

func currentWorktreeMatches(path, worktreeID string) bool {
	if worktreeID == mainWorktreeID {
		return true
	}
	marker, err := worktreeIDPath(path)
	if err != nil {
		return false
	}
	id, err := readWorktreeID(path, marker)
	return err == nil && id == worktreeID
}

// mainRepoLabel returns the tab label for the currently checked-out tree.
// The branch is more useful than the project directory here because the first
// tab is always the current checkout.
func mainRepoLabel(absPath, branch string) string {
	short := strings.TrimPrefix(branch, "refs/heads/")
	if short != "" {
		return short
	}
	return linkedRepoLabel(absPath)
}

// linkedRepoLabel returns the tab label for an additional worktree.
func linkedRepoLabel(absPath string) string {
	base := filepath.Base(filepath.Clean(absPath))
	if base == "." || base == string(filepath.Separator) {
		return ""
	}
	return base
}
