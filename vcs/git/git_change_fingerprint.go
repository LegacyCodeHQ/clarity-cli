package git

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type changedFileVersion struct {
	path string
	mode string
	blob string
}

// WorktreeChangeFingerprint fingerprints the paths, modes, and raw blob IDs
// for the dirty files in state. Unsupported status entries yield no fingerprint.
func WorktreeChangeFingerprint(repoPath string, state RepositoryState) (string, error) {
	var files []changedFileVersion
	seen := make(map[string]bool)
	args := []string{"hash-object", "--no-filters", "--"}
	for entry := range strings.SplitSeq(state.Status, "\x00") {
		if entry == "" {
			continue
		}
		if len(entry) < 4 {
			return "", nil
		}
		status, path := entry[:2], entry[3:]
		switch status {
		case "??", " M", "M ", "MM", "A ", "AM", "AD", " D", "D ", "MD":
		default:
			return "", nil
		}
		if seen[path] || validateGitRelPath(path) != nil {
			return "", nil
		}
		seen[path] = true
		fullPath := filepath.Join(repoPath, filepath.FromSlash(path))
		info, err := os.Lstat(fullPath)
		if os.IsNotExist(err) && strings.Contains(status, "D") {
			files = append(files, changedFileVersion{path: path})
			continue
		}
		if err != nil {
			return "", err
		}
		if !info.Mode().IsRegular() {
			return "", nil
		}
		mode := "100644"
		if info.Mode()&0o100 != 0 {
			mode = "100755"
		}
		files = append(files, changedFileVersion{path: path, mode: mode})
		args = append(args, path)
	}

	if len(args) > 3 {
		output, stderr, err := runGitCommand(repoPath, args...)
		if err != nil {
			return "", gitCommandError(err, stderr)
		}
		blobs := strings.Fields(string(output))
		if len(blobs) != len(args)-3 {
			return "", fmt.Errorf("git returned %d blob IDs for %d files", len(blobs), len(args)-3)
		}
		next := 0
		for i := range files {
			if files[i].mode != "" {
				files[i].blob = blobs[next]
				next++
			}
		}
	}
	return changeFingerprint(files), nil
}

// DirectCommitChangeFingerprint fingerprints a single-parent commit's changes
// when base is its parent. Merges and longer histories yield no fingerprint.
func DirectCommitChangeFingerprint(repoPath, base, head string) (string, error) {
	if err := validateGitRef(head); err != nil {
		return "", err
	}
	parents, stderr, err := runGitCommand(repoPath, "rev-list", "--parents", "-1", head, "--")
	if err != nil {
		return "", gitCommandError(err, stderr)
	}
	fields := strings.Fields(string(parents))
	if len(fields) != 2 || fields[0] != head || fields[1] != base {
		return "", nil
	}
	raw, stderr, err := runGitCommand(repoPath, "diff-tree", "--raw", "-r", "-z", "--no-abbrev", "--no-renames", "--no-commit-id", base, head, "--")
	if err != nil {
		return "", gitCommandError(err, stderr)
	}
	if len(raw) == 0 {
		return "", nil
	}

	entries := strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
	if len(entries)%2 != 0 {
		return "", fmt.Errorf("unexpected git diff-tree record count")
	}
	files := make([]changedFileVersion, 0, len(entries)/2)
	for i := 0; i < len(entries); i += 2 {
		fields := strings.Fields(entries[i])
		if len(fields) != 5 || !strings.HasPrefix(fields[0], ":") {
			return "", fmt.Errorf("unexpected git diff-tree record")
		}
		file := changedFileVersion{path: entries[i+1], mode: fields[1], blob: fields[3]}
		switch file.mode {
		case "100644", "100755":
		case "000000":
			file.mode, file.blob = "", ""
		default:
			return "", nil
		}
		files = append(files, file)
	}
	return changeFingerprint(files), nil
}

func changeFingerprint(files []changedFileVersion) string {
	if len(files) == 0 {
		return ""
	}
	slices.SortFunc(files, func(a, b changedFileVersion) int { return strings.Compare(a.path, b.path) })
	h := sha256.New()
	for _, file := range files {
		// Git paths cannot contain NUL, so these fields have unambiguous boundaries.
		_, _ = io.WriteString(h, file.path+"\x00"+file.mode+"\x00"+file.blob+"\x00")
	}
	return hex.EncodeToString(h.Sum(nil))
}
