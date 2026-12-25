package watch

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLinkedWorktreeID_StableUntilGitRecreatesWorktree(t *testing.T) {
	repo := initRepoWithCommit(t)
	path := filepath.Join(t.TempDir(), "linked")
	runGit(t, repo, "worktree", "add", "-b", "feature-a", path)
	first, err := linkedWorktreeID(path)
	require.NoError(t, err)
	assert.True(t, currentWorktreeMatches(path, first))

	// Read from disk again, as a new watch process would on the same checkout.
	rediscovered, err := linkedWorktreeID(path)
	require.NoError(t, err)
	assert.Equal(t, first, rediscovered)

	runGit(t, repo, "worktree", "remove", "--force", path)
	runGit(t, repo, "worktree", "add", "-b", "feature-b", path)
	assert.False(t, currentWorktreeMatches(path, first))
	replacement, err := linkedWorktreeID(path)
	require.NoError(t, err)
	assert.NotEqual(t, first, replacement)
	assert.True(t, currentWorktreeMatches(path, replacement))
	assert.False(t, currentWorktreeMatches(path, first))
}

func TestMainRepoLabel(t *testing.T) {
	cases := []struct {
		branch string
		want   string
	}{
		{"", "clarity-cli"},
		{"refs/heads/main", "main"},
		{"refs/heads/feat/foo", "feat/foo"},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, mainRepoLabel("/Users/ragu/clarity-cli", c.branch), "branch=%q", c.branch)
	}
}

func TestLinkedRepoLabel(t *testing.T) {
	cases := []struct {
		path string
		want string
	}{
		{"/Users/ragu/clarity-cli", "clarity-cli"},
		{"/tmp/foo-feat", "foo-feat"},
		{"/", ""},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, linkedRepoLabel(c.path), "path=%q", c.path)
	}
}
