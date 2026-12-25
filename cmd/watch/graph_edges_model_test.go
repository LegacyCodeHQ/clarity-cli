package watch

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/LegacyCodeHQ/clarity/cmd/show/formatters"
	"github.com/stretchr/testify/require"
)

func TestWatchGraphEdgesModel(t *testing.T) {
	fixtures, err := filepath.Glob("testdata/protocol/snapshots/watch_graph_edges/*.snapshot")
	require.NoError(t, err)
	require.NotEmpty(t, fixtures)
	for _, fixture := range fixtures {
		t.Run(strings.TrimSuffix(filepath.Base(fixture), ".snapshot"), func(t *testing.T) {
			edits, expected := readWatchModelSnapshot(t, fixture, "edges")
			dir, opts := replayGraphEdgeEdits(t, edits)
			dot := renderGraphModel(t, dir, opts, "dot")
			mermaid := renderGraphModel(t, dir, opts, "mermaid")
			bPath := "b.ts"
			if graphModelDOTNode(dot, "moved.ts") != "" {
				require.Empty(t, graphModelDOTNode(dot, bPath))
				bPath = "moved.ts"
			}
			require.Equal(t, expected, graphEdgeModelView(t, bPath, readModelDOTEdges(t, dot)), "DOT")
			require.Equal(t, expected, graphEdgeModelView(t, bPath, readModelMermaidEdges(t, dot, mermaid)), "Mermaid")
		})
	}
}

func replayGraphEdgeEdits(t *testing.T, edits []string) (string, *watchOptions) {
	t.Helper()
	dir := t.TempDir()
	initGitRepo(t, dir)
	const a = "import './b';\nexport const a = 1;\n"
	const b = "import './c';\nexport const b = 1;\n"
	const c = "import './a';\nexport const c = 1;\n"
	const testA = "import './a';\nexport const testA = 1;\n"
	writeGraphModelFile(t, dir, "a.ts", a)
	writeGraphModelFile(t, dir, "b.ts", b)
	writeGraphModelFile(t, dir, "c.ts", c)
	writeGraphModelFile(t, dir, "a.test.ts", testA)
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "seed imports")

	// Make the files visible in the default Watch scope without changing imports.
	const working = "// working tree edit\n"
	writeGraphModelFile(t, dir, "a.ts", a+working)
	writeGraphModelFile(t, dir, "b.ts", b+working)
	writeGraphModelFile(t, dir, "c.ts", c+working)
	writeGraphModelFile(t, dir, "a.test.ts", testA+working)
	opts := &watchOptions{}
	for _, edit := range edits {
		switch edit {
		case "removeForward":
			writeGraphModelFile(t, dir, "a.ts", "export const a = 1;\n")
		case "removeBack":
			writeGraphModelFile(t, dir, "c.ts", "export const c = 1;\n")
		case "addShortCycle":
			writeGraphModelFile(t, dir, "b.ts", "import './a';\n"+b)
		case "moveB":
			runGit(t, dir, "mv", "b.ts", "moved.ts")
			writeGraphModelFile(t, dir, "a.ts", strings.Replace(a, "'./b'", "'./moved'", 1))
		case "deleteC":
			require.NoError(t, os.Remove(filepath.Join(dir, "c.ts")))
		case "showLabels":
			opts.edgeLabels = true
		case "addPhantom":
			writeGraphModelFile(t, dir, "lib.rs", `pub fn value() -> i32 { 1 }

#[cfg(test)]
mod tests {
    #[test]
    fn evaluates_value() { assert_eq!(super::value(), 1); }
}
`)
		default:
			t.Fatalf("unknown edge edit %q", edit)
		}
	}
	return dir, opts
}

type renderedModelEdge struct {
	from  string
	to    string
	style string
	label string
}

func readModelDOTEdges(t *testing.T, graph string) []renderedModelEdge {
	t.Helper()
	pattern := regexp.MustCompile(`(?m)^  "([^"]+)" -> "([^"]+)"(?: \[([^\n]*)\])?;$`)
	labelPattern := regexp.MustCompile(`label="([a-z]{3})"`)
	var edges []renderedModelEdge
	for _, match := range pattern.FindAllStringSubmatch(graph, -1) {
		from, to, attrs := match[1], match[2], match[3]
		label := ""
		if value := labelPattern.FindStringSubmatch(attrs); len(value) == 2 {
			label = value[1]
		}
		style := "ordinary"
		switch {
		case strings.Contains(attrs, "style=dotted"):
			require.Contains(t, attrs, "color=darkgreen")
			style = "phantom"
		case strings.Contains(attrs, "style=dashed"):
			require.Contains(t, attrs, `color="#cc3333"`)
			require.NotContains(t, attrs, "style=solid")
			style = "historical"
		case strings.Contains(attrs, "style=solid"):
			require.Contains(t, attrs, "color=red")
			require.Contains(t, attrs, "penwidth=2.0")
			style = "cycle"
		default:
			require.True(t, attrs == "" || attrs == `label="`+label+`"`, "unexpected DOT edge attributes %q", attrs)
		}
		edges = append(edges, renderedModelEdge{from, to, style, label})
	}
	return edges
}

func readModelMermaidEdges(t *testing.T, dot, graph string) []renderedModelEdge {
	t.Helper()
	fileNames := make(map[string]string)
	for _, path := range []string{"a.ts", "b.ts", "moved.ts", "c.ts", "a.test.ts", "lib.rs"} {
		_, attrs, found := strings.Cut(graphModelDOTNode(dot, path), "[label=")
		if !found {
			continue
		}
		quoted, err := strconv.QuotedPrefix(attrs)
		require.NoError(t, err)
		label, err := strconv.Unquote(quoted)
		require.NoError(t, err)
		id := graphModelMermaidID(t, graph, strings.ReplaceAll(label, "\n", "<br/>"))
		fileNames[id] = path
		if path == "lib.rs" {
			fileNames[id+"p"] = "lib.rs::tests"
		}
	}
	pattern := regexp.MustCompile(`(?m)^    (n[0-9]+p?) (-->|-\.->)(?:\|([a-z]{3})\|)? (n[0-9]+p?)$`)
	var edges []renderedModelEdge
	var dotted []bool
	for _, match := range pattern.FindAllStringSubmatch(graph, -1) {
		from, to := fileNames[match[1]], fileNames[match[4]]
		require.NotEmpty(t, from, "unknown Mermaid source %s", match[1])
		require.NotEmpty(t, to, "unknown Mermaid destination %s", match[4])
		edges = append(edges, renderedModelEdge{from, to, "ordinary", match[3]})
		dotted = append(dotted, match[2] == "-.->")
	}

	styles := regexp.MustCompile(`(?m)^    linkStyle ([0-9]+) (.+)$`)
	for _, match := range styles.FindAllStringSubmatch(graph, -1) {
		index, err := strconv.Atoi(match[1])
		require.NoError(t, err)
		require.Less(t, index, len(edges), "Mermaid style references missing arrow")
		require.Equal(t, "ordinary", edges[index].style, "duplicate Mermaid style for arrow %d", index)
		switch match[2] {
		case "stroke:#CC3333,stroke-width:2px,stroke-dasharray: 5 5":
			edges[index].style = "historical"
		case "stroke:#d62728,stroke-width:3px":
			edges[index].style = "cycle"
		case "stroke:#228B22,stroke-dasharray: 5 5":
			edges[index].style = "phantom"
		default:
			t.Fatalf("unexpected Mermaid edge style %q", match[2])
		}
	}
	for i, edge := range edges {
		require.Equal(t, edge.style == "phantom", dotted[i], "unexpected Mermaid arrow for %s to %s", edge.from, edge.to)
	}
	return edges
}

func graphEdgeModelView(t *testing.T, bPath string, edges []renderedModelEdge) string {
	t.Helper()
	byEndpoints := make(map[[2]string]renderedModelEdge)
	for _, edge := range edges {
		key := [2]string{edge.from, edge.to}
		require.NotContains(t, byEndpoints, key, "duplicate rendered edge")
		byEndpoints[key] = edge
	}
	names := []struct{ name, from, to string }{
		{"aToB", "a.ts", bPath},
		{"bToA", bPath, "a.ts"},
		{"bToC", bPath, "c.ts"},
		{"cToA", "c.ts", "a.ts"},
		{"testToA", "a.test.ts", "a.ts"},
		{"phantomToSource", "lib.rs::tests", "lib.rs"},
	}
	pathState := "original"
	if bPath == "moved.ts" {
		pathState = "moved"
	}
	fields := []string{"bPath = " + pathState}
	for _, name := range names {
		key := [2]string{name.from, name.to}
		edge, ok := byEndpoints[key]
		style, label := "absent", "hidden"
		if ok {
			delete(byEndpoints, key)
			style = edge.style
			if edge.label != "" {
				require.Equal(t, formatters.EdgeLabel(name.from, name.to), edge.label)
				label = "shown"
			}
		}
		fields = append(fields, fmt.Sprintf("%s = (style = %s, label = %s)", name.name, style, label))
	}
	require.Empty(t, byEndpoints, "unexpected directed edges")
	return "(" + strings.Join(fields, ", ") + ")"
}
