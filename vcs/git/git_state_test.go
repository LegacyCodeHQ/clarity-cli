package git

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetRepositoryState_IdentifiesUnbornBranch(t *testing.T) {
	dir := t.TempDir()
	_, stderr, err := runGitCommand(dir, "init", "-b", "trunk")
	require.NoError(t, gitCommandError(err, stderr))

	state, err := GetRepositoryState(dir)
	require.NoError(t, err)
	assert.Equal(t, HEADState{Ref: "refs/heads/trunk", Commit: unbornHeadSignature}, state.HEAD)
}

func TestRepositoryState_DirtyPathsKeepsRawNamesAndRenameDestinations(t *testing.T) {
	state := RepositoryState{Status: " M a file.ts\x00R  new\nname.ts\x00old name.ts\x00?? tab\tname.ts\x00"}
	assert.Equal(t, []string{"a file.ts", "new\nname.ts", "tab\tname.ts"}, state.DirtyPaths())
}

func TestGetRepositoryStateSignature_ChangesAfterCommit(t *testing.T) {
	dir := t.TempDir()
	setupGitRepo(t, dir)

	createFile(t, dir, "main.go", "package main\n")
	gitAdd(t, dir, "main.go")
	gitCommit(t, dir, "initial")

	before, err := GetRepositoryStateSignature(dir)
	require.NoError(t, err)

	createFile(t, dir, "main.go", "package main\n\nfunc main() {}\n")
	gitAdd(t, dir, "main.go")
	gitCommit(t, dir, "second")

	after, err := GetRepositoryStateSignature(dir)
	require.NoError(t, err)

	assert.NotEqual(t, before, after)
}

func TestGetRepositoryStateSignature_ChangesOnStagingTransition(t *testing.T) {
	dir := t.TempDir()
	setupGitRepo(t, dir)

	createFile(t, dir, "main.go", "package main\n")
	gitAdd(t, dir, "main.go")
	gitCommit(t, dir, "initial")

	clean, err := GetRepositoryStateSignature(dir)
	require.NoError(t, err)

	createFile(t, dir, "main.go", "package main\n\nfunc main() {}\n")
	dirtyUnstaged, err := GetRepositoryStateSignature(dir)
	require.NoError(t, err)

	gitAdd(t, dir, "main.go")
	dirtyStaged, err := GetRepositoryStateSignature(dir)
	require.NoError(t, err)

	assert.NotEqual(t, clean, dirtyUnstaged)
	assert.NotEqual(t, dirtyUnstaged, dirtyStaged)
}
