package blood

import (
	"path/filepath"
	"strings"

	"github.com/LegacyCodeHQ/clarity/vcs"
)

const extension = ".blood"

func isTestFile(path string, reader vcs.ContentReader) bool {
	if filepath.Ext(path) != extension || isManifest(path) {
		return false
	}
	if isTestPath(path) {
		return true
	}
	if reader == nil {
		return false
	}
	source, err := reader(path)
	if err != nil {
		return false
	}
	return containsTests(source)
}

func isManifest(path string) bool {
	base := filepath.Base(path)
	return base == "package.blood" || base == "workspace.blood"
}

func isTestPath(path string) bool {
	base := filepath.Base(path)
	return base == "tests.blood" || strings.HasSuffix(base, "_tests.blood") ||
		strings.HasSuffix(base, "_test.blood") || strings.HasSuffix(base, "_spec.blood") ||
		strings.Contains("/"+filepath.ToSlash(path), "/tests/")
}
