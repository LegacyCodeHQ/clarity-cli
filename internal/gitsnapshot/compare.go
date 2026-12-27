package gitsnapshot

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"sync"
)

const reportGitComparison = "Please share this warning at https://github.com/LegacyCodeHQ/clarity-cli/issues"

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
	reportComparison(primary, native, err)
	return primary, nil
}

func reportComparison(primary, native []Blob, nativeErr error) {
	if nativeErr != nil {
		message := "libgit2 snapshot read failed; using batched Git. " + reportGitComparison
		// Native error text can contain paths and object IDs. Only include
		// the fixed operation name and numeric result from the native API.
		var failure *nativeGitError
		if errors.As(nativeErr, &failure) {
			slog.Warn(message, "native_operation", failure.operation, "native_code", failure.code)
		} else {
			slog.Warn(message)
		}
		return
	}

	var presenceMismatches, contentMismatches int
	for i, blob := range primary {
		switch {
		case blob.Present != native[i].Present:
			presenceMismatches++
		case blob.Present && !bytes.Equal(blob.Data, native[i].Data):
			contentMismatches++
		}
	}
	if presenceMismatches != 0 || contentMismatches != 0 {
		slog.Warn("Git snapshot readers disagree; using batched Git. "+reportGitComparison,
			"presence_mismatches", presenceMismatches, "content_mismatches", contentMismatches)
	}
}
