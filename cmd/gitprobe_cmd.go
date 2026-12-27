//go:build gitprobe

package cmd

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/LegacyCodeHQ/clarity/internal/gitsnapshot"
	"github.com/spf13/cobra"
)

func init() {
	rootCmd.AddCommand(&cobra.Command{
		Use:    "git-snapshot-probe <cli|batch|native> <repo> <index|commit-id> <path>...",
		Hidden: true,
		Args:   cobra.MinimumNArgs(4),
		RunE: func(cmd *cobra.Command, args []string) error {
			blobs, err := gitsnapshot.Read(cmd.Context(), args[0], args[1], args[2], args[3:])
			if err != nil {
				return err
			}
			hash := sha256.New()
			var present, size int
			for i, blob := range blobs {
				fmt.Fprintf(hash, "%s\x00%t\x00%d\x00", args[i+3], blob.Present, len(blob.Data))
				hash.Write(blob.Data)
				if blob.Present {
					present++
					size += len(blob.Data)
				}
			}
			return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{
				"present": present, "missing": len(blobs) - present, "bytes": size,
				"digest": hex.EncodeToString(hash.Sum(nil)),
			})
		},
	})
}
