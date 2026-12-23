package depgraph

import (
	"io/fs"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBloodGraphResolvesDefinitionsInSnapshot(t *testing.T) {
	root := t.TempDir()
	sources := map[string]string{
		"main.blood": `namespace app
fn entry(x: Widget) -> u64 {
    let other = helper()
    let _ = lib.fetch()
    let _ = Widget.new()
    let _ = Widget.Ready
    let _ = missing.fetch()
    let _ = hidden()
    let _ = app.qualified_hidden()
    let _ = outside()
    let _ = test_helper()
    let _ = ambiguous()
    let _ = "lib.unused()"
    other
}
namespace another
fn entry() { later() }`,
		"helper.blood":          "namespace app\nfn helper() -> u64 { 1 }",
		"widget.blood":          "namespace app\nenum Widget { Ready }",
		"widget_build.blood":    "namespace app\nfn Widget.new() -> Widget { .Ready }",
		"library.blood":         "namespace lib\npub fn fetch() {}",
		"unused.blood":          "namespace lib\npub fn unused() {}",
		"later.blood":           "namespace another\nfn later() {}",
		"hidden.blood":          "namespace app\npriv fn hidden() {}",
		"qualified.blood":       "namespace app\npriv fn qualified_hidden() {}",
		"outside/lib.blood":     "namespace app\npriv fn outside() {}",
		"outside/package.blood": `Package { name: "outside" }`,
		"first.blood":           "namespace app\nfn ambiguous() {}",
		"second.blood":          "namespace app\nfn ambiguous() {}",
		"test_helpers.blood":    "namespace app\nfn plain_helper() {}",
		"app_tests.blood": `namespace app
fn test_helper() {}
test "entry" { entry(.Ready); plain_helper() }`,
		"inline.blood": `namespace app
test "helper" { test_helper() }`,
		"package.blood": `Package { name: "app" }`,
	}
	var paths []string
	for name := range sources {
		paths = append(paths, filepath.Join(root, name))
	}
	reader := func(path string) ([]byte, error) {
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return nil, err
		}
		source, ok := sources[filepath.ToSlash(relative)]
		if !ok {
			return nil, fs.ErrNotExist
		}
		return []byte(source), nil
	}

	graph, err := BuildDependencyGraph(paths, reader)
	require.NoError(t, err)
	adjacency, err := AdjacencyList(graph)
	require.NoError(t, err)
	dependencies := func(source string) []string {
		var targets []string
		for _, target := range adjacency[filepath.Join(root, source)] {
			targets = append(targets, filepath.Base(target))
		}
		return targets
	}
	require.ElementsMatch(t, []string{"helper.blood", "hidden.blood", "library.blood", "later.blood", "widget.blood", "widget_build.blood"}, dependencies("main.blood"))
	require.ElementsMatch(t, []string{"main.blood", "test_helpers.blood"}, dependencies("app_tests.blood"))
	require.Equal(t, []string{"app_tests.blood"}, dependencies("inline.blood"))
	require.Empty(t, dependencies("package.blood"))

	scope := []string{filepath.Join(root, "main.blood"), filepath.Join(root, "library.blood")}
	graph, err = BuildDependencyGraphInUniverse(scope, paths, reader)
	require.NoError(t, err)
	adjacency, err = AdjacencyList(graph)
	require.NoError(t, err)
	require.Equal(t, []string{"library.blood"}, dependencies("main.blood"))
}
