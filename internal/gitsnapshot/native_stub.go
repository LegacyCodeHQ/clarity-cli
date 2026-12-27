//go:build !libgit2probe || !cgo

package gitsnapshot

import (
	"context"
	"fmt"
)

const nativeAvailable = false

func readNative(context.Context, string, string, []string) ([]Blob, error) {
	return nil, fmt.Errorf("native backend requires the libgit2probe build tag")
}
