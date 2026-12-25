package watch

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/LegacyCodeHQ/clarity/depgraph/registry"
	"github.com/LegacyCodeHQ/clarity/vcs/git"
)

type sourceFingerprint [sha256.Size]byte

// fingerprintDirtySources samples only the source paths Git already reports as
// changed. Comparing the bytes also catches rewrites that preserve mtime and size.
func fingerprintDirtySources(root string, state git.RepositoryState) (sourceFingerprint, error) {
	if state.Status == "" {
		return sourceFingerprint{}, nil
	}
	fingerprint := sha256.New()
	var buffer []byte
	var readErrors error
	for _, path := range state.DirtyPaths() {
		if !registry.IsSupportedLanguageExtension(filepath.Ext(path)) {
			continue
		}
		if buffer == nil {
			buffer = make([]byte, 32*1024)
		}
		if err := hashDirtySource(fingerprint, buffer, root, path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			readErrors = errors.Join(readErrors, fmt.Errorf("%s: %w", path, err))
		}
	}
	return sourceFingerprint(fingerprint.Sum(nil)), readErrors
}

func hashDirtySource(fingerprint hash.Hash, buffer []byte, root, path string) error {
	fullPath := filepath.Join(root, filepath.FromSlash(path))
	info, err := os.Stat(fullPath)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	file, err := os.Open(fullPath)
	if err != nil {
		return err
	}
	defer file.Close()

	contents := sha256.New()
	// Restrict the source to io.Reader so CopyBuffer uses the shared buffer.
	if _, err := io.CopyBuffer(contents, struct{ io.Reader }{file}, buffer); err != nil {
		return err
	}
	_, _ = io.WriteString(fingerprint, path)
	_, _ = fingerprint.Write([]byte{0})
	_, _ = fingerprint.Write(contents.Sum(nil))
	return nil
}
