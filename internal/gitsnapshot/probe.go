package gitsnapshot

import (
	"context"
	"encoding/hex"
	"fmt"
	"path"
	"strings"
)

// Read loads exactly the requested blobs. The revision is the stage-zero index
// or an immutable commit ID. Paths are repository-relative Git paths.
func Read(ctx context.Context, backend, repo, revision string, paths []string) ([]Blob, error) {
	if revision != Index {
		if _, err := hex.DecodeString(revision); err != nil || (len(revision) != 40 && len(revision) != 64) {
			return nil, fmt.Errorf("pass index or a full commit ID")
		}
	}
	for _, name := range paths {
		if name == "." || name == ".." || name != path.Clean(name) || path.IsAbs(name) ||
			strings.HasPrefix(name, "../") || strings.ContainsRune(name, 0) {
			return nil, fmt.Errorf("invalid repository path %q", name)
		}
	}

	switch backend {
	case "cli":
		blobs := make([]Blob, 0, len(paths))
		for _, name := range paths {
			result, err := readBatch(ctx, repo, revision, []string{name})
			if err != nil {
				return nil, err
			}
			blobs = append(blobs, result[0])
		}
		return blobs, nil
	case "batch":
		return readBatch(ctx, repo, revision, paths)
	case "native":
		return readNative(ctx, repo, revision, paths)
	default:
		return nil, fmt.Errorf("unknown read backend %q", backend)
	}
}
