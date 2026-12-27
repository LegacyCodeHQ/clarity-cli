package git

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestGetRepositoryPollStateUsesOneGitCommand(t *testing.T) {
	dir := t.TempDir()
	setupGitRepo(t, dir)
	createFile(t, dir, "source.ts", "export const value = 1;\n")
	gitAdd(t, dir, "source.ts")
	gitCommit(t, dir, "seed")
	expected, err := GetRepositoryState(dir)
	require.NoError(t, err)

	trace := filepath.Join(t.TempDir(), "git-trace.jsonl")
	t.Setenv("GIT_TRACE2_EVENT", trace)
	actual, err := GetRepositoryPollState(dir)
	require.NoError(t, err)
	require.Equal(t, expected, actual)

	raw, err := os.ReadFile(trace)
	require.NoError(t, err)
	var commands []string
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		var entry struct {
			Event string   `json:"event"`
			Args  []string `json:"argv"`
		}
		require.NoError(t, json.Unmarshal([]byte(line), &entry))
		if entry.Event == "start" {
			require.GreaterOrEqual(t, len(entry.Args), 3)
			require.Equal(t, "--no-optional-locks", entry.Args[1])
			commands = append(commands, entry.Args[2])
		}
	}
	require.Equal(t, []string{"status"}, commands)
}

func TestGetRepositoryPollStateMatchesCheckoutAndDirtyPaths(t *testing.T) {
	dir := t.TempDir()
	setupGitRepo(t, dir)
	check := func() RepositoryState {
		t.Helper()
		expected, err := GetRepositoryState(dir)
		require.NoError(t, err)
		actual, err := GetRepositoryPollState(dir)
		require.NoError(t, err)
		require.Equal(t, expected, actual)
		return actual
	}
	run := func(args ...string) {
		t.Helper()
		_, stderr, err := runGitCommand(dir, args...)
		require.NoError(t, gitCommandError(err, stderr))
	}

	require.Equal(t, unbornHeadSignature, check().HEAD.Commit)
	createFile(t, dir, "# branch.head old.ts", "export const value = 1;\n")
	gitAdd(t, dir, "# branch.head old.ts")
	gitCommit(t, dir, "seed")
	before := check()

	run("switch", "-c", "same-commit")
	afterSwitch := check()
	require.Equal(t, before.HEAD.Commit, afterSwitch.HEAD.Commit)
	require.Equal(t, "refs/heads/same-commit", afterSwitch.HEAD.Ref)

	run("mv", "# branch.head old.ts", "new name.ts")
	createFile(t, dir, "untracked.ts", "export {};\n")
	require.Equal(t, []string{"new name.ts", "untracked.ts"}, check().DirtyPaths())
	gitCommit(t, dir, "rename")
	afterCommit := check()
	require.NotEqual(t, before.HEAD.Commit, afterCommit.HEAD.Commit)
	require.Equal(t, []string{"untracked.ts"}, afterCommit.DirtyPaths())

	run("switch", "--detach")
	require.Empty(t, check().HEAD.Ref)
	run("switch", "-c", "(detached)")
	require.Equal(t, "refs/heads/(detached)", check().HEAD.Ref)
}

func TestParseRepositoryPollStateKeepsUnmergedAndRawPaths(t *testing.T) {
	raw := "# branch.oid abc\x00# branch.head main\x00" +
		"u UU N... 100644 100644 100644 100644 a b c conflicted.ts\x00" +
		"1 .M N... 100644 100644 100644 a b  leading.ts\x00" +
		"? filename\twith\nspaces.ts\x00"
	state, branch, err := parseRepositoryPollState(raw)
	require.NoError(t, err)
	require.Equal(t, "main", branch)
	require.Equal(t, "UU conflicted.ts\x00 M  leading.ts\x00?? filename\twith\nspaces.ts\x00", state.Status)
	require.Equal(t, []string{"conflicted.ts", " leading.ts", "filename\twith\nspaces.ts"}, state.DirtyPaths())
}
