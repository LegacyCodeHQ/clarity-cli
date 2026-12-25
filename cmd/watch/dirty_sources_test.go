package watch

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LegacyCodeHQ/clarity/vcs/git"
	"github.com/stretchr/testify/require"
)

func BenchmarkFingerprintDirtySources(b *testing.B) {
	const fileSize = 16 * 1024
	for _, count := range []int{0, 100, 1000} {
		b.Run(fmt.Sprintf("%d_files", count), func(b *testing.B) {
			root := b.TempDir()
			content := make([]byte, fileSize)
			var status strings.Builder
			for i := range count {
				name := fmt.Sprintf("source-%04d.ts", i)
				require.NoError(b, os.WriteFile(filepath.Join(root, name), content, 0o644))
				fmt.Fprintf(&status, " M %s\x00", name)
			}
			state := git.RepositoryState{Status: status.String()}
			b.SetBytes(int64(count * fileSize))
			b.ReportAllocs()
			for b.Loop() {
				_, err := fingerprintDirtySources(root, state)
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
