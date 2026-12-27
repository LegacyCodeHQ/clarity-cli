// Package gitsnapshot reads blobs from immutable Git trees and the stage-zero index.
package gitsnapshot

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
)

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
	cmd.Env = append(cmd.Environ(), "LC_ALL=C")
	cmd.Stdin = strings.NewReader(input.String())
	output, err := cmd.Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			if strings.Contains(string(exit.Stderr), "unknown switch 'Z'") {
				return nil, ErrBatchUnsupported
			}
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
