package blood

import (
	"fmt"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/LegacyCodeHQ/clarity/depgraph/moduleapi"
	"github.com/LegacyCodeHQ/clarity/vcs"
)

type resolver struct {
	paths  []string
	reader vcs.ContentReader
	once   sync.Once
	files  map[string]sourceFile
	index  map[string][]definition
}

type sourceFile struct {
	items      []declaration
	testOnly   bool
	packageDir string
	err        error
}

type definition struct {
	path       string
	packageDir string
	private    bool
	fileOnly   bool
	testOnly   bool
}

func (r *resolver) buildIndex() {
	r.files = make(map[string]sourceFile, len(r.paths))
	r.index = make(map[string][]definition)
	packageDirs := make(map[string]bool)
	var paths []string
	seen := make(map[string]bool)
	for _, path := range r.paths {
		if filepath.Base(path) == "package.blood" {
			packageDirs[filepath.Dir(path)] = true
		}
		if !isManifest(path) && !seen[path] {
			seen[path] = true
			paths = append(paths, path)
		}
	}

	files := make([]sourceFile, len(paths))
	workers := min(runtime.GOMAXPROCS(0), len(paths), 8)
	var wg sync.WaitGroup
	for worker := range workers {
		wg.Go(func() {
			for i := worker; i < len(paths); i += workers {
				files[i] = r.readSource(paths[i], packageDirs)
			}
		})
	}
	wg.Wait()

	for i, path := range paths {
		file := files[i]
		r.files[path] = file
		indexDeclarations(r.index, path, file.packageDir, file.items, file.testOnly)
	}
}

func (r *resolver) readSource(path string, packageDirs map[string]bool) sourceFile {
	source, err := r.reader(path)
	if err != nil {
		return sourceFile{err: fmt.Errorf("failed to read %s: %w", path, err)}
	}
	items, err := parseDeclarations(source)
	if err != nil {
		return sourceFile{err: fmt.Errorf("failed to parse %s: %w", path, err)}
	}
	return sourceFile{
		items: items, testOnly: isTestPath(path), packageDir: packageDirectory(path, packageDirs),
	}
}

// In a partial snapshot without a manifest, sibling files in one directory
// are the only evidence of a shared package.
func packageDirectory(path string, manifests map[string]bool) string {
	dir := filepath.Dir(path)
	for current := dir; ; current = filepath.Dir(current) {
		if manifests[current] {
			return current
		}
		if filepath.Dir(current) == current {
			return dir
		}
	}
}

func indexDeclarations(index map[string][]definition, path, pkg string, items []declaration, testOnly bool) {
	owners := make(map[string]bool)
	for _, item := range items {
		if item.ownerType && item.name != "" {
			owners[bindingName(item, nil)] = true
		}
	}
	// Keep the binding key on each item for resolving references from qualified definitions.
	for i := range items {
		item := &items[i]
		written := item.name
		item.name = bindingName(*item, owners)
		if item.name != "" {
			owner := bindingOwner(item.name)
			fileOnly := strings.Contains(written, ".") && (item.name != written || owners[owner])
			index[item.name] = append(index[item.name], definition{
				path: path, packageDir: pkg, private: item.private, fileOnly: fileOnly, testOnly: testOnly,
			})
		}
	}
}

func bindingName(item declaration, owners map[string]bool) string {
	if item.name == "" {
		return ""
	}
	dot := strings.LastIndexByte(item.name, '.')
	if dot < 0 {
		return qualify(item.namespace, item.name)
	}
	if item.companion && (item.name[0] >= 'A' && item.name[0] <= 'Z' ||
		owners[qualify(item.namespace, item.name[:dot])]) {
		return qualify(item.namespace, item.name)
	}
	return item.name
}

func qualify(namespace, name string) string {
	if namespace == "" {
		return name
	}
	return namespace + "." + name
}

func (r *resolver) ResolveProjectImports(path, _, _ string) ([]string, error) {
	if isManifest(path) {
		return nil, nil
	}
	r.once.Do(r.buildIndex)
	file := r.files[path]
	if file.err != nil {
		return nil, file.err
	}
	dependencies := make(map[string]bool)
	for _, item := range file.items {
		owner := bindingOwner(item.name)
		for _, ref := range item.refs {
			dep := r.resolve(path, file.packageDir, item.namespace, owner, ref, file.testOnly || item.test)
			if dep != "" && dep != path {
				dependencies[dep] = true
			}
		}
	}
	var result []string
	for dep := range dependencies {
		result = append(result, dep)
	}
	sort.Strings(result)
	return result, nil
}

func bindingOwner(name string) string {
	if dot := strings.LastIndexByte(name, '.'); dot >= 0 {
		return name[:dot]
	}
	return ""
}

func (r *resolver) resolve(path, pkg, namespace, owner, name string, includeTests bool) string {
	absolute := strings.HasPrefix(name, "std.")
	for name != "" {
		if !absolute {
			if dep, found := r.lookup(qualify(namespace, name), path, pkg, includeTests, !strings.Contains(name, ".")); found {
				return dep
			}
			if owner != "" && owner != namespace && !strings.Contains(name, ".") {
				if dep, found := r.lookup(qualify(owner, name), path, pkg, includeTests, false); found {
					return dep
				}
			}
		}
		if dep, found := r.lookup(name, path, pkg, includeTests, false); found {
			return dep
		}
		dot := strings.LastIndexByte(name, '.')
		if dot < 0 {
			break
		}
		name = name[:dot]
	}
	return ""
}

func (r *resolver) lookup(name, caller, pkg string, includeTests, siblingPrivate bool) (string, bool) {
	var public, private string
	var publicAmbiguous, privateAmbiguous bool
	for _, def := range r.index[name] {
		if def.testOnly && !includeTests {
			continue
		}
		if def.private {
			if def.path == caller {
				return caller, true
			}
			if siblingPrivate && !def.fileOnly && def.packageDir == pkg {
				privateAmbiguous = privateAmbiguous || (private != "" && private != def.path)
				private = def.path
			}
			continue
		}
		publicAmbiguous = publicAmbiguous || (public != "" && public != def.path)
		public = def.path
	}
	if privateAmbiguous || (private == "" && publicAmbiguous) {
		return "", true // Do not fall back to a shorter name.
	}
	if private != "" {
		return private, true
	}
	return public, public != ""
}

func (*resolver) FinalizeGraph(moduleapi.Graph) error { return nil }
