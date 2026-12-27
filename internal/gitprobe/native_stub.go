//go:build gitprobe && !libgit2probe

package gitprobe

import (
	"context"
	"fmt"
)

func readNative(context.Context, string, string, []string) ([]Blob, error) {
	return nil, fmt.Errorf("native backend requires the libgit2probe build tag")
}
