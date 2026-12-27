package gitsnapshot

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"sync"
)

const reportGitComparison = "Please report this diagnostic at https://github.com/LegacyCodeHQ/clarity-cli/issues"

var (
	warnNativeUnavailable sync.Once
	warnBatchUnavailable  sync.Once
)

// ReadCommitBlobs uses batched Git for an immutable commit. In comparison mode
// libgit2 also reads the same paths, and differences are logged to the console.
func ReadCommitBlobs(ctx context.Context, repo, commit string, paths []string) ([]Blob, error) {
	primary, err := Read(ctx, "batch", repo, commit, paths)
	if os.Getenv("CLARITY_GIT_COMPARE") != "1" {
		return primary, err
	}
	if errors.Is(err, ErrBatchUnsupported) {
		warnBatchUnavailable.Do(func() {
			slog.Warn("Git snapshot comparison requires Git with cat-file -Z support")
		})
	}
	if err != nil {
		return primary, err
	}
	if !nativeAvailable {
		warnNativeUnavailable.Do(func() {
			slog.Warn("Git snapshot comparison requires a Clarity build with libgit2 support")
		})
		return primary, nil
	}

	native, err := Read(ctx, "native", repo, commit, paths)
	reportComparison(commit, paths, primary, native, err)
	return primary, nil
}

func reportComparison(commit string, paths []string, primary, native []Blob, nativeErr error) {
	if nativeErr != nil {
		slog.Warn("Git snapshot comparison failed; using batched Git. "+reportGitComparison,
			"commit", commit, "paths", len(paths), "error", nativeErr)
		return
	}

	var presenceMismatches, contentMismatches int
	var firstPath string
	for i, blob := range primary {
		switch {
		case blob.Present != native[i].Present:
			presenceMismatches++
		case blob.Present && !bytes.Equal(blob.Data, native[i].Data):
			contentMismatches++
		default:
			continue
		}
		if firstPath == "" {
			firstPath = paths[i]
		}
	}
	if firstPath != "" {
		slog.Warn("Git snapshot readers disagree; using batched Git. "+reportGitComparison,
			"commit", commit, "paths", len(paths), "first_path", firstPath,
			"presence_mismatches", presenceMismatches, "content_mismatches", contentMismatches)
	}
}
