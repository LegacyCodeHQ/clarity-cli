package git

import (
	"fmt"
	"strings"
)

// GetRepositoryPollState reads the branch, commit and dirty paths in one Git
// status call. It returns the same status record format as GetRepositoryState.
func GetRepositoryPollState(repoPath string) (RepositoryState, error) {
	// A background status read must not rewrite the index and trigger its own
	// filesystem notification.
	output, stderr, err := runGitCommand(repoPath, "--no-optional-locks", "status", "--porcelain=v2", "--branch", "--no-ahead-behind", "--untracked-files=all", "-z")
	if err != nil {
		return RepositoryState{}, gitCommandError(err, stderr)
	}
	state, branch, err := parseRepositoryPollState(string(output))
	if err != nil {
		return RepositoryState{}, err
	}

	// Git uses "(detached)" as a sentinel even if a branch has that name.
	// A HEAD targeting a ref outside refs/heads can also be printed verbatim.
	if branch == "(detached)" || strings.HasPrefix(branch, "refs/") {
		state.HEAD, err = GetHEADState(repoPath)
		if err != nil {
			return RepositoryState{}, err
		}
		return state, nil
	}
	state.HEAD.Ref = "refs/heads/" + branch
	return state, nil
}

func parseRepositoryPollState(output string) (RepositoryState, string, error) {
	var branch, commit string
	var status strings.Builder
	var renameSourcePending bool
	for record := range strings.SplitSeq(output, "\x00") {
		if record == "" {
			continue
		}
		if renameSourcePending {
			status.WriteString(record)
			status.WriteByte(0)
			renameSourcePending = false
			continue
		}

		switch record[0] {
		case '#':
			if value, ok := strings.CutPrefix(record, "# branch.head "); ok {
				branch = value
			}
			if value, ok := strings.CutPrefix(record, "# branch.oid "); ok {
				commit = value
			}
		case '?':
			status.WriteByte('?')
			status.WriteString(record)
			status.WriteByte(0)
		case '1', '2', 'u':
			// Split only the metadata fields. The last field is the exact
			// path, which may contain spaces, tabs or newlines.
			fieldCount := 9
			switch record[0] {
			case '2':
				fieldCount = 10
				renameSourcePending = true
			case 'u':
				fieldCount = 11
			}
			fields := strings.SplitN(record, " ", fieldCount)
			if len(fields) != fieldCount || len(fields[1]) != 2 || fields[fieldCount-1] == "" {
				return RepositoryState{}, "", fmt.Errorf("malformed Git porcelain v2 status record")
			}
			status.WriteString(strings.ReplaceAll(fields[1], ".", " "))
			status.WriteByte(' ')
			status.WriteString(fields[fieldCount-1])
			status.WriteByte(0)
		default:
			return RepositoryState{}, "", fmt.Errorf("unexpected Git porcelain v2 status record type %q", record[0])
		}
	}
	if branch == "" || commit == "" || renameSourcePending {
		return RepositoryState{}, "", fmt.Errorf("incomplete Git porcelain v2 status")
	}
	if commit == "(initial)" {
		commit = unbornHeadSignature
	}
	return RepositoryState{HEAD: HEADState{Commit: commit}, Status: status.String()}, branch, nil
}
