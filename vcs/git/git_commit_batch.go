package git

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/LegacyCodeHQ/clarity/internal/gitsnapshot"
	"github.com/LegacyCodeHQ/clarity/vcs"
)

// BatchCommitContentReader preloads the known files from a commit. Resolvers
// can still read extra paths from the same commit as they discover them.
func BatchCommitContentReader(ctx context.Context, repoPath, ref string, absPaths []string, compareNativeGit bool) (vcs.ContentReader, error) {
	if len(absPaths) == 0 {
		return GitCommitContentReader(repoPath, ref), nil
	}
	if err := validateGitRef(ref); err != nil {
		return nil, err
	}
	// Pin the commit before reading, so a moving ref cannot make the two
	// backends compare different commits.
	out, stderr, err := runGitCommand(repoPath, "rev-parse", "--verify", ref+"^{commit}")
	if err != nil {
		return nil, gitCommandError(err, stderr)
	}
	commit := strings.TrimSpace(string(out))
	legacy := GitCommitContentReader(repoPath, commit)

	paths := make([]string, len(absPaths))
	for i, absPath := range absPaths {
		paths[i] = filepath.ToSlash(getRelativePath(absPath, repoPath))
	}
	ctx, cancel := context.WithTimeout(ctx, gitCommandTimeout)
	defer cancel()
	blobs, err := gitsnapshot.ReadCommitBlobs(ctx, repoPath, commit, paths, compareNativeGit)
	if errors.Is(err, gitsnapshot.ErrBatchUnsupported) {
		return legacy, nil
	}
	if err != nil {
		return nil, err
	}
	cache := make(map[string]gitsnapshot.Blob, len(absPaths))
	for i, absPath := range absPaths {
		cache[absPath] = blobs[i]
	}
	return func(absPath string) ([]byte, error) {
		blob, ok := cache[absPath]
		if !ok {
			return legacy(absPath)
		}
		if !blob.Present {
			return nil, fmt.Errorf("%s does not exist in %s: %w", absPath, commit, fs.ErrNotExist)
		}
		return blob.Data, nil
	}, nil
}
