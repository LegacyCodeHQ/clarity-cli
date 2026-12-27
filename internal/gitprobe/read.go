//go:build gitprobe

// Package gitprobe compares read-only snapshot access in an experimental CLI.
package gitprobe

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"os/exec"
	"path"
	"strconv"
	"strings"
)

const Index = "index"

type Blob struct {
	Data    []byte
	Present bool
}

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

func readBatch(ctx context.Context, repo, revision string, paths []string) ([]Blob, error) {
	var input strings.Builder
	prefix := revision + ":"
	if revision == Index {
		prefix = ":0:"
	}
	for _, name := range paths {
		input.WriteString(prefix)
		input.WriteString(name)
		input.WriteByte(0)
	}
	cmd := exec.CommandContext(ctx, "git", "cat-file", "--batch", "-Z")
	cmd.Dir = repo
	cmd.Stdin = strings.NewReader(input.String())
	output, err := cmd.Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			return nil, fmt.Errorf("git cat-file: %w: %s", err, exit.Stderr)
		}
		return nil, fmt.Errorf("git cat-file: %w", err)
	}

	reader := bufio.NewReader(bytes.NewReader(output))
	blobs := make([]Blob, 0, len(paths))
	for _, name := range paths {
		header, err := reader.ReadString(0)
		if err != nil {
			return nil, fmt.Errorf("read blob header for %q: %w", name, err)
		}
		header = strings.TrimSuffix(header, "\x00")
		if header == prefix+name+" missing" {
			blobs = append(blobs, Blob{})
			continue
		}
		fields := strings.Fields(header)
		if len(fields) != 3 || fields[1] != "blob" {
			return nil, fmt.Errorf("expected blob for %q, got %q", name, header)
		}
		size, err := strconv.Atoi(fields[2])
		if err != nil || size < 0 || size >= len(output) {
			return nil, fmt.Errorf("invalid blob size for %q: %q", name, fields[2])
		}
		contents := make([]byte, size)
		if _, err := io.ReadFull(reader, contents); err != nil {
			return nil, fmt.Errorf("read blob bytes for %q: %w", name, err)
		}
		if end, err := reader.ReadByte(); err != nil || end != 0 {
			return nil, fmt.Errorf("unterminated blob for %q", name)
		}
		blobs = append(blobs, Blob{Data: contents, Present: true})
	}
	if _, err := reader.Peek(1); err != io.EOF {
		return nil, fmt.Errorf("unexpected trailing Git output")
	}
	return blobs, nil
}
