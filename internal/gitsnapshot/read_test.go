//go:build libgit2probe && cgo

package gitsnapshot

import (
	"bytes"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSnapshotParity(t *testing.T) {
	repo := t.TempDir()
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

	runGit(t, repo, "init", "-b", "main")
	runGit(t, repo, "config", "user.email", "probe@example.invalid")
	runGit(t, repo, "config", "user.name", "Git probe")
	const main = "import './main';\n"
	const auth = "import './auth';\n"
	const cache = "import './cache';\n"
	const text = "export {};\n"
	write(repo, "app.ts", main)
	write(repo, "old name.ts", text)
	write(repo, "removed.ts", text)
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-m", "seed")
	base := runGit(t, repo, "rev-parse", "HEAD")

	write(repo, "app.ts", auth)
	runGit(t, repo, "add", "app.ts")
	write(repo, "app.ts", cache)
	want(repo, Index, []string{"app.ts"}, []Blob{present(auth)})
	want(repo, base, []string{"app.ts"}, []Blob{present(main)})
	runGit(t, repo, "commit", "-m", "commit only the staged import")
	commit := runGit(t, repo, "rev-parse", "HEAD")
	want(repo, commit, []string{"app.ts"}, []Blob{present(auth)})
	disk, err := os.ReadFile(filepath.Join(repo, "app.ts"))
	require.NoError(t, err)
	require.Equal(t, cache, string(disk))

	linked := filepath.Join(t.TempDir(), "linked")
	runGit(t, repo, "worktree", "add", "-b", "topic", linked)
	runGit(t, linked, "mv", "old name.ts", "new name.ts")
	runGit(t, linked, "rm", "removed.ts")
	write(linked, "app.ts", cache)
	runGit(t, linked, "add", "app.ts")
	paths := []string{"app.ts", "old name.ts", "new name.ts", "removed.ts"}
	want(linked, Index, paths, []Blob{present(cache), {}, present(text), {}})
	want(linked, commit, paths, []Blob{present(auth), present(text), {}, present(text)})
	want(repo, Index, paths, []Blob{present(auth), present(text), {}, present(text)})
}

func TestCommitComparisonReportsRealMismatch(t *testing.T) {
	repo := t.TempDir()
	runGit(t, repo, "init", "-b", "main")
	runGit(t, repo, "config", "user.email", "probe@example.invalid")
	runGit(t, repo, "config", "user.name", "Git probe")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "app.ts"), []byte("original bytes"), 0o644))
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-m", "original")
	original := runGit(t, repo, "rev-parse", "HEAD")
	require.NoError(t, os.WriteFile(filepath.Join(repo, "app.ts"), []byte("replacement bytes"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(repo, "extra.ts"), nil, 0o644))
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-m", "replacement")
	replacement := runGit(t, repo, "rev-parse", "HEAD")
	// Git honors replacement refs. libgit2 reads the original commit object.
	runGit(t, repo, "replace", original, replacement)

	var console bytes.Buffer
	logger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&console, nil)))
	t.Cleanup(func() { slog.SetDefault(logger) })

	paths := []string{"app.ts", "extra.ts", "missing.ts"}
	t.Setenv("CLARITY_GIT_COMPARE", "")
	uncompared, err := ReadCommitBlobs(t.Context(), repo, original, paths)
	require.NoError(t, err)
	require.Empty(t, console.String())

	t.Setenv("CLARITY_GIT_COMPARE", "1")
	matching, err := ReadCommitBlobs(t.Context(), repo, replacement, paths)
	require.NoError(t, err)
	require.Equal(t, uncompared, matching)
	require.Empty(t, console.String())

	compared, err := ReadCommitBlobs(t.Context(), repo, original, paths)
	require.NoError(t, err)
	require.Equal(t, uncompared, compared)
	require.Equal(t, "replacement bytes", string(compared[0].Data))
	require.True(t, compared[1].Present)
	require.False(t, compared[2].Present)
	require.Contains(t, console.String(), "presence_mismatches=1")
	require.Contains(t, console.String(), "content_mismatches=1")
	require.Contains(t, console.String(), "Please share this warning")
	assertPrivateDetailsOmitted := func() {
		t.Helper()
		for _, private := range []string{repo, original, replacement, "app.ts", "extra.ts", "missing.ts", "replacement bytes", "original bytes"} {
			require.NotContains(t, console.String(), private)
		}
	}
	assertPrivateDetailsOmitted()

	console.Reset()
	// A loose object missing from the original history can still be read by
	// Git through the replacement ref. libgit2 cannot resolve that object.
	require.NoError(t, os.Remove(filepath.Join(repo, ".git", "objects", original[:2], original[2:])))
	failedShadow, err := ReadCommitBlobs(t.Context(), repo, original, paths)
	require.NoError(t, err)
	require.Equal(t, uncompared, failedShadow)
	require.Contains(t, console.String(), "native_operation=resolve_commit")
	require.Contains(t, console.String(), "native_code=-3")
	require.Contains(t, console.String(), "Please share this warning")
	assertPrivateDetailsOmitted()
}

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	return strings.TrimSpace(string(out))
}
