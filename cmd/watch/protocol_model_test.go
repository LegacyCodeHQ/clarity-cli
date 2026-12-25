package watch

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/LegacyCodeHQ/clarity/cmd/watch/protocol"
	"github.com/stretchr/testify/require"
)

func TestWatchProtocolLifecycleModel(t *testing.T) {
	fixtures, err := filepath.Glob("testdata/protocol/snapshots/lifecycle/*.snapshot")
	require.NoError(t, err)
	require.NotEmpty(t, fixtures)

	for _, fixture := range fixtures {
		t.Run(strings.TrimSuffix(filepath.Base(fixture), ".snapshot"), func(t *testing.T) {
			operations, expected := readWatchModelSnapshot(t, fixture, "subscribe")

			const linked = "wt-linked"
			b := newBroker()
			b.registerWorktree(protocol.WorktreeDescriptor{ID: "main", Kind: protocol.WorktreeKindMain, Active: true})
			b.registerWorktree(protocol.WorktreeDescriptor{ID: linked, Kind: protocol.WorktreeKindLinked, Active: true})
			b.publish("main", "digraph { main }")
			slowClient := b.subscribe()
			defer b.unsubscribe(slowClient)

			for step, operation := range operations {
				switch operation {
				case "publish":
					b.publish(linked, fmt.Sprintf("digraph { step%d }", step))
				case "finish":
					b.markWorktreeFinished(linked)
				case "close":
					b.closeWorktree(linked)
				default:
					t.Fatalf("unknown model operation %q", operation)
				}
			}

			reconnected := b.subscribe()
			defer b.unsubscribe(reconnected)
			require.Len(t, reconnected, 1, "reconnect should queue a complete view")
			require.Len(t, slowClient, 1, "slow clients should get the latest view")
			payload := <-reconnected
			require.Equal(t, payload, <-slowClient)
			require.Equal(t, expected, lifecycleView(payload, linked))
		})
	}
}

func readWatchModelSnapshot(t *testing.T, path, entry string) ([]string, string) {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	require.Len(t, lines, 3)
	call, ok := strings.CutPrefix(strings.TrimSpace(lines[1]), entry+"([")
	require.True(t, ok, "expected a %s call in %s", entry, path)
	operations, ok := strings.CutSuffix(call, "])")
	require.True(t, ok, "expected a list of operations in %s", path)
	expected, ok := strings.CutPrefix(strings.TrimSpace(lines[2]), "returns ")
	require.True(t, ok, "expected a return value in %s", path)
	if operations == "" {
		return nil, expected
	}
	return strings.Split(operations, ", "), expected
}

func lifecycleView(payload protocol.GraphStreamPayload, linked string) string {
	phase := "closed"
	for _, tree := range payload.Worktrees {
		if tree.ID == linked {
			phase = "finished"
			if tree.Active {
				phase = "active"
			}
		}
	}

	var mainWorking, linkedWorking, linkedArchived int
	for _, snapshot := range payload.WorkingSnapshots {
		switch snapshot.WorktreeID {
		case "main":
			mainWorking++
		case linked:
			linkedWorking++
		}
	}
	for _, collection := range payload.PastCollections {
		if collection.WorktreeID == linked {
			linkedArchived += len(collection.Snapshots)
		}
	}

	return fmt.Sprintf("(mainWorking = %d, linkedPhase = %s, linkedWorking = %d, linkedArchived = %d)",
		mainWorking, phase, linkedWorking, linkedArchived)
}
