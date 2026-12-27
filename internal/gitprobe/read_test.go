//go:build gitprobe && libgit2probe

package gitprobe

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSnapshotParity(t *testing.T) {
	repo := t.TempDir()
	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", out)
		return strings.TrimSpace(string(out))
	}
	write := func(dir, name, data string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644))
	}
	want := func(dir, revision string, paths []string, expected []Blob) {
		t.Helper()
		for _, backend := range []string{"cli", "batch", "native"} {
			got, err := Read(t.Context(), backend, dir, revision, paths)
			require.NoError(t, err, "%s", backend)
			require.Equal(t, expected, got, "%s %s", backend, revision)
		}
	}
	present := func(data string) Blob {
		return Blob{Present: true, Data: []byte(data)}
	}

	runGit(repo, "init", "-b", "main")
	runGit(repo, "config", "user.email", "probe@example.invalid")
	runGit(repo, "config", "user.name", "Git probe")
	const main = "import './main';\n"
	const auth = "import './auth';\n"
	const cache = "import './cache';\n"
	const text = "export {};\n"
	write(repo, "app.ts", main)
	write(repo, "old name.ts", text)
	write(repo, "removed.ts", text)
	runGit(repo, "add", ".")
	runGit(repo, "commit", "-m", "seed")
	base := runGit(repo, "rev-parse", "HEAD")

	write(repo, "app.ts", auth)
	runGit(repo, "add", "app.ts")
	write(repo, "app.ts", cache)
	want(repo, Index, []string{"app.ts"}, []Blob{present(auth)})
	want(repo, base, []string{"app.ts"}, []Blob{present(main)})
	runGit(repo, "commit", "-m", "commit only the staged import")
	commit := runGit(repo, "rev-parse", "HEAD")
	want(repo, commit, []string{"app.ts"}, []Blob{present(auth)})
	disk, err := os.ReadFile(filepath.Join(repo, "app.ts"))
	require.NoError(t, err)
	require.Equal(t, cache, string(disk))

	linked := filepath.Join(t.TempDir(), "linked")
	runGit(repo, "worktree", "add", "-b", "topic", linked)
	runGit(linked, "mv", "old name.ts", "new name.ts")
	runGit(linked, "rm", "removed.ts")
	write(linked, "app.ts", cache)
	runGit(linked, "add", "app.ts")
	paths := []string{"app.ts", "old name.ts", "new name.ts", "removed.ts"}
	want(linked, Index, paths, []Blob{present(cache), {}, present(text), {}})
	want(linked, commit, paths, []Blob{present(auth), present(text), {}, present(text)})
	want(repo, Index, paths, []Blob{present(auth), present(text), {}, present(text)})
}
