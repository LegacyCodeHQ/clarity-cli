package watch

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

const watcherResourceFixtureEnv = "CLARITY_WATCHER_RESOURCE_FIXTURE"
const watcherResourceDirEnv = "CLARITY_WATCHER_RESOURCE_DIR"
const watcherResourceFDLimit = 96

func TestWatcherResourcesModel(t *testing.T) {
	fixtures, err := filepath.Glob("testdata/protocol/snapshots/watcher_resources/*.snapshot")
	require.NoError(t, err)
	require.NotEmpty(t, fixtures)
	executable, err := os.Executable()
	require.NoError(t, err)

	for _, fixture := range fixtures {
		t.Run(strings.TrimSuffix(filepath.Base(fixture), ".snapshot"), func(t *testing.T) {
			// Lower the descriptor limit only in the replay process.
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, executable, "-test.run=^TestWatcherResourceReplayProcess$")
			// The parent cleans up the files even if the child leaks descriptors.
			cmd.Env = append(os.Environ(), watcherResourceFixtureEnv+"="+fixture, watcherResourceDirEnv+"="+t.TempDir())
			output, err := cmd.CombinedOutput()
			require.NoError(t, err, "%s", output)
		})
	}
}

func TestWatcherResourceReplayProcess(t *testing.T) {
	fixture := os.Getenv(watcherResourceFixtureEnv)
	if fixture == "" {
		t.Skip("run through TestWatcherResourcesModel")
	}
	operations, expected := readWatchModelSnapshot(t, fixture, "observe")
	root := os.Getenv(watcherResourceDirEnv)
	require.NotEmpty(t, root)
	files := make(map[watchFileIdentity]struct{})
	normal := filepath.Join(root, "normal")
	crowded := filepath.Join(root, "crowded")
	makeWatchResourceDir(t, files, normal, 3)
	makeWatchResourceDir(t, files, crowded, watcherResourceFDLimit+32)
	limit := &unix.Rlimit{Cur: watcherResourceFDLimit, Max: watcherResourceFDLimit}
	require.NoError(t, unix.Setrlimit(unix.RLIMIT_NOFILE, limit))

	var watcher *fsnotify.Watcher
	for _, operation := range operations {
		switch operation {
		case "start":
			require.Nil(t, watcher)
			var err error
			watcher, err = fsnotify.NewWatcher()
			require.NoError(t, err)
			require.NoError(t, watcher.Add(normal))
		case "stop":
			require.NotNil(t, watcher)
			closeWatchResourceWatcher(t, watcher)
			watcher = nil
		case "failRegistration":
			require.Nil(t, watcher)
			partial, err := fsnotify.NewWatcher()
			require.NoError(t, err)
			require.ErrorIs(t, partial.Add(crowded), unix.EMFILE)
			require.Positive(t, countWatchResourceFDs(files), "registration must open some descriptors before failing")
			closeWatchResourceWatcher(t, partial)
		default:
			t.Fatalf("unknown watcher resource operation %q", operation)
		}
	}
	status := "idle"
	if watcher != nil {
		status = "watching"
		defer closeWatchResourceWatcher(t, watcher)
	}
	actual := fmt.Sprintf("(status = %s, filesystemHandles = %d)", status, countWatchResourceFDs(files))
	require.Equal(t, expected, actual)
}

func closeWatchResourceWatcher(t *testing.T, watcher *fsnotify.Watcher) {
	t.Helper()
	require.NoError(t, watcher.Close())
	for range watcher.Events {
	}
}

type watchFileIdentity struct {
	device uint64
	inode  uint64
}

func makeWatchResourceDir(t *testing.T, files map[watchFileIdentity]struct{}, dir string, count int) {
	t.Helper()
	require.NoError(t, os.Mkdir(dir, 0o755))
	remember := func(path string) {
		var stat unix.Stat_t
		require.NoError(t, unix.Stat(path, &stat))
		files[watchFileIdentity{uint64(stat.Dev), stat.Ino}] = struct{}{}
	}
	remember(dir)
	for i := range count {
		path := filepath.Join(dir, fmt.Sprintf("file-%d.ts", i))
		require.NoError(t, os.WriteFile(path, []byte("export {};\n"), 0o644))
		remember(path)
	}
}

func countWatchResourceFDs(files map[watchFileIdentity]struct{}) int {
	count := 0
	for fd := range watcherResourceFDLimit {
		var stat unix.Stat_t
		if unix.Fstat(fd, &stat) == nil {
			if _, tracked := files[watchFileIdentity{uint64(stat.Dev), stat.Ino}]; tracked {
				count++
			}
		}
	}
	return count
}
