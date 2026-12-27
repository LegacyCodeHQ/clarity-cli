package gitsnapshot

import "errors"

const Index = "index"

// ErrBatchUnsupported reports that the installed Git cannot use NUL-delimited batch output.
var ErrBatchUnsupported = errors.New("git cat-file does not support -Z")

type Blob struct {
	Data    []byte
	Present bool
}
