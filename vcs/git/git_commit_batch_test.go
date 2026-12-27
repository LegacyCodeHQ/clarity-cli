package git

import (
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBatchCommitContentReaderPinsRef(t *testing.T) {
	repo := t.TempDir()
	setupGitRepo(t, repo)
	createFile(t, repo, "app.go", "package old\n")
	createFile(t, repo, "go.mod", "module example.com/old\n")
	gitAdd(t, repo, ".")
	gitCommit(t, repo, "initial snapshot")
	app := filepath.Join(repo, "app.go")
	missing := filepath.Join(repo, "later.go")
	reader, err := BatchCommitContentReader(t.Context(), repo, "HEAD", []string{app, missing}, false)
	require.NoError(t, err)

	createFile(t, repo, "app.go", "package newer\n")
	createFile(t, repo, "later.go", "package newer\n")
	createFile(t, repo, "go.mod", "module example.com/newer\n")
	gitAdd(t, repo, ".")
	gitCommit(t, repo, "new head")

	data, err := reader(app)
	require.NoError(t, err)
	require.Equal(t, "package old\n", string(data))
	_, err = reader(missing)
	require.ErrorIs(t, err, fs.ErrNotExist)
	data, err = reader(filepath.Join(repo, "go.mod"))
	require.NoError(t, err)
	require.Equal(t, "module example.com/old\n", string(data))
}

func TestBatchCommitContentReaderFallsBackOnOldGit(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires a POSIX shell for the Git shim")
	}
	repo := t.TempDir()
	setupGitRepo(t, repo)
	createFile(t, repo, "app.go", "package app\n")
	gitAdd(t, repo, ".")
	gitCommit(t, repo, "snapshot")

	gitPath, err := exec.LookPath("git")
	require.NoError(t, err)
	shim := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(shim, "git"), []byte(`#!/bin/sh
if [ "$*" = "cat-file --batch -Z" ]; then
    printf "error: unknown switch 'Z'\n" >&2
    exit 129
fi
exec "$CLARITY_TEST_GIT" "$@"
`), 0o755))
	t.Setenv("CLARITY_TEST_GIT", gitPath)
	t.Setenv("PATH", shim+string(os.PathListSeparator)+os.Getenv("PATH"))

	app := filepath.Join(repo, "app.go")
	reader, err := BatchCommitContentReader(t.Context(), repo, "HEAD", []string{app}, false)
	require.NoError(t, err)
	data, err := reader(app)
	require.NoError(t, err)
	require.Equal(t, "package app\n", string(data))
}
