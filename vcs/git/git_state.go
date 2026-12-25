package git

import (
	"errors"
	"fmt"
	"os/exec"
	"strings"
)

const unbornHeadSignature = "(unborn)"

// HEADState identifies both the checkout and the commit observed in it.
type HEADState struct {
	Ref    string // Empty for detached HEAD.
	Commit string // Full hash, or the unborn HEAD marker.
}

// RepositoryState combines the checkout with porcelain status.
type RepositoryState struct {
	HEAD   HEADState
	Status string // NUL-delimited porcelain v1 status.
}

// GetRepositoryState reads the checkout and current porcelain status.
func GetRepositoryState(repoPath string) (RepositoryState, error) {
	head, err := GetHEADState(repoPath)
	if err != nil {
		return RepositoryState{}, err
	}
	status, err := getPorcelainStatus(repoPath, "-z")
	if err != nil {
		return RepositoryState{}, err
	}
	return RepositoryState{HEAD: head, Status: status}, nil
}

// DirtyPaths returns paths relative to the repository root. Rename and copy
// entries name the destination first in NUL-delimited porcelain output.
func (s RepositoryState) DirtyPaths() []string {
	var paths []string
	skipSource := false
	for entry := range strings.SplitSeq(s.Status, "\x00") {
		if skipSource {
			skipSource = false
			continue
		}
		if len(entry) < 4 {
			continue
		}
		paths = append(paths, entry[3:])
		skipSource = strings.ContainsAny(entry[:2], "RC")
	}
	return paths
}

// GetRepositoryStateSignature returns a compact signature of repository state.
// It includes HEAD and porcelain status so callers can detect commit/index/worktree transitions.
func GetRepositoryStateSignature(repoPath string) (string, error) {
	head, err := GetHEADSignature(repoPath)
	if err != nil {
		return "", err
	}

	status, err := getPorcelainStatus(repoPath)
	if err != nil {
		return "", err
	}

	return fmt.Sprintf("%s\n%s", head, strings.TrimSpace(status)), nil
}

func getPorcelainStatus(repoPath string, options ...string) (string, error) {
	args := append([]string{"status", "--porcelain", "--untracked-files=all"}, options...)
	status, stderr, err := runGitCommand(repoPath, args...)
	if err != nil {
		return "", gitCommandError(err, stderr)
	}
	return string(status), nil
}

// GetHEADState distinguishes branch checkouts from changes to a branch tip.
func GetHEADState(repoPath string) (HEADState, error) {
	ref, stderr, err := runGitCommand(repoPath, "symbolic-ref", "--quiet", "HEAD")
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 || stderr != "" {
			return HEADState{}, gitCommandError(err, stderr)
		}
		commit, err := GetHEADSignature(repoPath)
		return HEADState{Commit: commit}, err
	}

	branch := strings.TrimSpace(string(ref))
	// Resolve the observed ref so a concurrent switch cannot pair that branch
	// with a hash from a different branch.
	commit, err := resolveHEADSignature(repoPath, branch)
	return HEADState{Ref: branch, Commit: commit}, err
}

// GetHEADSignature returns the full HEAD commit hash or the unborn HEAD marker.
func GetHEADSignature(repoPath string) (string, error) {
	return resolveHEADSignature(repoPath, "HEAD")
}

func resolveHEADSignature(repoPath, ref string) (string, error) {
	head, stderr, err := runGitCommand(repoPath, "rev-parse", "--verify", ref)
	if err == nil {
		return strings.TrimSpace(string(head)), nil
	}

	if strings.Contains(strings.ToLower(stderr), "needed a single revision") {
		return unbornHeadSignature, nil
	}

	return "", gitCommandError(err, stderr)
}
