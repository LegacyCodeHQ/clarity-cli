package gitsnapshot

import (
	"errors"
	"fmt"
)

const Index = "index"

// ErrBatchUnsupported reports that the installed Git cannot use NUL-delimited batch output.
var ErrBatchUnsupported = errors.New("git cat-file does not support -Z")

type Blob struct {
	Data    []byte
	Present bool
}

type nativeGitError struct {
	operation string
	code      int
	detail    string
}

func (e *nativeGitError) Error() string {
	if e.detail == "" {
		return fmt.Sprintf("%s failed (%d)", e.operation, e.code)
	}
	return fmt.Sprintf("%s failed (%d): %s", e.operation, e.code, e.detail)
}
