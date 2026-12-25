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

func TestWatchGraphPresentationModel(t *testing.T) {
	fixtures, err := filepath.Glob("testdata/protocol/snapshots/watch_graph_presentation/*.snapshot")
	require.NoError(t, err)
	require.NotEmpty(t, fixtures)
	for _, fixture := range fixtures {
		name := strings.TrimSuffix(filepath.Base(fixture), ".snapshot")
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			initGitRepo(t, dir)
			switch {
			case strings.HasPrefix(name, "color"):
				operations, expected := readWatchModelSnapshot(t, fixture, "colors")
				require.Equal(t, expected, replayGraphColors(t, dir, operations))
			case strings.HasPrefix(name, "file"):
				operations, expected := readWatchModelSnapshot(t, fixture, "lifecycle")
				require.Equal(t, expected, replayGraphFileLifecycle(t, dir, operations))
			case strings.HasPrefix(name, "rust"):
				operations, expected := readWatchModelSnapshot(t, fixture, "rust")
				require.Equal(t, expected, replayGraphRustChanges(t, dir, operations))
			default:
				t.Fatalf("unknown graph presentation fixture %q", name)
			}
		})
	}
}

func writeGraphModelFile(t *testing.T, dir, path, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, path), []byte(content), 0o644))
}

func renderGraphModel(t *testing.T, dir string, opts *watchOptions, format string) string {
	t.Helper()
	formatter, err := formatters.NewFormatter(format)
	require.NoError(t, err)
	graph, err := buildGraph(dir, opts, formatter)
	require.NoError(t, err)
	return graph
}

func replayGraphColors(t *testing.T, dir string, operations []string) string {
	t.Helper()
	files := make(map[string][]string)
	suffixes := map[string]string{"jsFile": ".js", "pyFile": ".py", "tsFile": ".ts", "tsTest": ".test.ts"}
	for i, operation := range operations {
		suffix, ok := suffixes[operation]
		require.True(t, ok, "unknown color input %q", operation)
		path := fmt.Sprintf("node%d%s", i, suffix)
		content := "export const value = 1;\n"
		if operation == "pyFile" {
			content = "value = 1\n"
		}
		writeGraphModelFile(t, dir, path, content)
		files[operation] = append(files[operation], path)
	}
	dot := renderGraphModel(t, dir, &watchOptions{}, "dot")
	mermaid := renderGraphModel(t, dir, &watchOptions{}, "mermaid")
	fillPattern := regexp.MustCompile(`fillcolor=([^,\]]+)`)
	var dotRoles, mermaidRoles []string
	paletteFills := make(map[string]string)
	for _, group := range []string{"jsFile", "pyFile", "tsFile", "tsTest"} {
		paths := files[group]
		require.NotEmpty(t, paths)
		var dotRole, mermaidRole, groupFill string
		for _, path := range paths {
			line := graphModelDOTNode(dot, path)
			fill := fillPattern.FindStringSubmatch(line)
			require.Len(t, fill, 2, "missing fill for %s", path)
			id := graphModelMermaidID(t, mermaid, "🪴 "+path+"<br/>+1")
			actualDOTRole := map[string]string{"white": "neutral", "lightgreen": "testGreen"}[fill[1]]
			if actualDOTRole == "" {
				actualDOTRole = "palette"
			}
			var actualMermaidRole string
			switch classes := graphModelMermaidClasses(mermaid, id); {
			case len(classes) == 0:
				actualMermaidRole = "defaultFill"
			case len(classes) == 1 && classes[0] == "majorityExtension":
				require.Contains(t, mermaid, "classDef majorityExtension fill:#FFFFFF")
				actualMermaidRole = "neutral"
			case len(classes) == 1 && classes[0] == "testFile":
				require.Contains(t, mermaid, "classDef testFile fill:#90EE90")
				actualMermaidRole = "testGreen"
			default:
				t.Fatalf("unexpected Mermaid classes %v for %s", classes, path)
			}
			if groupFill != "" {
				require.Equal(t, groupFill, fill[1], "DOT fill within %s", group)
				require.Equal(t, mermaidRole, actualMermaidRole, "Mermaid role within %s", group)
			}
			groupFill, dotRole, mermaidRole = fill[1], actualDOTRole, actualMermaidRole
		}
		if dotRole == "palette" {
			require.NotContains(t, paletteFills, groupFill, "DOT must distinguish minority file types")
			paletteFills[groupFill] = group
		}
		dotRoles = append(dotRoles, dotRole)
		mermaidRoles = append(mermaidRoles, mermaidRole)
	}
	return fmt.Sprintf("(dot = (js = %s, py = %s, ts = %s, testFile = %s), mermaid = (js = %s, py = %s, ts = %s, testFile = %s))",
		dotRoles[0], dotRoles[1], dotRoles[2], dotRoles[3], mermaidRoles[0], mermaidRoles[1], mermaidRoles[2], mermaidRoles[3])
}

func replayGraphFileLifecycle(t *testing.T, dir string, operations []string) string {
	t.Helper()
	const keptLine = "export const keep = 1;\n"
	writeGraphModelFile(t, dir, "edited.ts", "export const value = 1;\n")
	writeGraphModelFile(t, dir, "deleted.ts", "import { value } from './edited';\nexport const deleted = value;\n")
	writeGraphModelFile(t, dir, "append.ts", keptLine)
	writeGraphModelFile(t, dir, "trim.ts", keptLine+"export const first = 2;\nexport const second = 3;\n")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "seed files")
	for _, operation := range operations {
		switch operation {
		case "createFile":
			writeGraphModelFile(t, dir, "added.ts", "export const added = 1;\n")
		case "replaceLine":
			writeGraphModelFile(t, dir, "edited.ts", "export const value = 2;\n")
		case "deleteFile":
			require.NoError(t, os.Remove(filepath.Join(dir, "deleted.ts")))
		case "appendLine":
			writeGraphModelFile(t, dir, "append.ts", keptLine+"export const extra = 2;\n")
		case "removeLines":
			writeGraphModelFile(t, dir, "trim.ts", keptLine)
		case "emptyFile":
			writeGraphModelFile(t, dir, "trim.ts", "")
		default:
			t.Fatalf("unknown file lifecycle operation %q", operation)
		}
	}

	dot := renderGraphModel(t, dir, &watchOptions{}, "dot")
	mermaid := renderGraphModel(t, dir, &watchOptions{}, "mermaid")
	added, _ := graphModelLabel(t, dot, mermaid, "added.ts")
	edited, editedID := graphModelLabel(t, dot, mermaid, "edited.ts")
	deleted, deletedID := graphModelLabel(t, dot, mermaid, "deleted.ts")
	additionsOnly, _ := graphModelLabel(t, dot, mermaid, "append.ts")
	deletionsOnly, _ := graphModelLabel(t, dot, mermaid, "trim.ts")
	link := "noLink"
	if deletedID != "" {
		require.Contains(t, graphModelDOTNode(dot, "deleted.ts"), `style="filled,dashed", fillcolor="#ffe6e6"`)
		require.Contains(t, graphModelMermaidClasses(mermaid, deletedID), "deletedFile")
		require.Contains(t, mermaid, "classDef deletedFile fill:#FFE6E6")
		edge := regexp.MustCompile(`"deleted\.ts" -> "edited\.ts" \[[^\n]*\]`).FindString(dot)
		require.Contains(t, edge, "style=dashed")
		require.Contains(t, edge, `color="#cc3333"`)
		require.Contains(t, mermaid, deletedID+" --> "+editedID)
		// This fixture has a single dependency, so its link style has index 0.
		require.Contains(t, mermaid, "linkStyle 0 stroke:#CC3333,stroke-width:2px,stroke-dasharray: 5 5")
		link = "historical"
	}
	return fmt.Sprintf("(addedFile = %s, editedFile = %s, deletedFile = %s, additionsOnly = %s, deletionsOnly = %s, link = %s)",
		added, edited, deleted, additionsOnly, deletionsOnly, link)
}

func replayGraphRustChanges(t *testing.T, dir string, operations []string) string {
	t.Helper()
	const prod = "pub fn value() -> i32 { 1 }\n"
	const testModule = "\n#[cfg(test)]\nmod tests {\n    use super::*;\n"
	const baselineTest = "    #[test]\n    fn baseline() { assert!(value() > 0); }\n"
	const removedTest = "    #[test]\n    fn old_case() { assert!(value() >= 1); }\n"
	const addedTest = "    #[test]\n    fn new_case() { assert!(value() < 10); }\n"
	const original = prod + testModule + baselineTest + removedTest + "}\n"
	writeGraphModelFile(t, dir, "lib.rs", original)
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "seed Rust source")
	content := original
	opts := &watchOptions{}
	for _, operation := range operations {
		switch operation {
		case "changeProd":
			content = strings.Replace(content, "{ 1 }", "{ 2 }", 1)
		case "addTest":
			content = strings.TrimSuffix(content, "}\n") + addedTest + "}\n"
		case "removeTest":
			content = strings.Replace(content, removedTest, "", 1)
		case "suppressPhantom":
			opts.noPhantom = true
		default:
			t.Fatalf("unknown Rust operation %q", operation)
		}
	}
	writeGraphModelFile(t, dir, "lib.rs", content)

	dot := renderGraphModel(t, dir, opts, "dot")
	mermaid := renderGraphModel(t, dir, opts, "mermaid")
	source, sourceID := graphModelLabel(t, dot, mermaid, "lib.rs")
	phantom, _ := graphModelLabel(t, dot, mermaid, "lib.rs::tests")
	edge := "noPhantomEdge"
	if graphModelDOTNode(dot, "lib.rs::tests") != "" {
		require.Contains(t, graphModelDOTNode(dot, "lib.rs::tests"), `style="filled,dotted", fillcolor=lightgreen`)
		require.Contains(t, dot, `"lib.rs::tests" -> "lib.rs" [style=dotted, color=darkgreen`)
		require.Contains(t, graphModelMermaidClasses(mermaid, sourceID+"p"), "phantomTest")
		require.Contains(t, mermaid, "classDef phantomTest fill:#90EE90")
		require.Contains(t, mermaid, sourceID+"p -.-> "+sourceID)
		require.Contains(t, mermaid, "linkStyle 0 stroke:#228B22")
		edge = "testToSource"
	} else {
		require.NotContains(t, mermaid, "classDef phantomTest")
	}
	return fmt.Sprintf("(source = %s, phantom = %s, edge = %s)", source, phantom, edge)
}

func graphModelDOTNode(graph, path string) string {
	prefix := "  " + strconv.Quote(path) + " [label="
	for _, line := range strings.Split(graph, "\n") {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	return ""
}

func graphModelMermaidID(t *testing.T, graph, label string) string {
	t.Helper()
	for _, line := range strings.Split(graph, "\n") {
		if id, found := strings.CutSuffix(strings.TrimSpace(line), `["`+label+`"]`); found {
			return id
		}
	}
	t.Fatalf("missing Mermaid node with label %q in:\n%s", label, graph)
	return ""
}

func graphModelMermaidClasses(graph, id string) []string {
	var classes []string
	for _, line := range strings.Split(graph, "\n") {
		members, ok := strings.CutPrefix(strings.TrimSpace(line), "class ")
		if !ok {
			continue
		}
		ids, style, ok := strings.Cut(members, " ")
		if ok {
			for _, member := range strings.Split(ids, ",") {
				if member == id {
					classes = append(classes, style)
				}
			}
		}
	}
	return classes
}

func graphModelLabel(t *testing.T, dot, mermaid, path string) (label, id string) {
	t.Helper()
	line := graphModelDOTNode(dot, path)
	if line == "" {
		return "(marker = absent, plus = 0, minus = 0)", ""
	}
	pattern := regexp.MustCompile(`label=("(?:\\.|[^"\\])*")`)
	match := pattern.FindStringSubmatch(line)
	require.Len(t, match, 2, "missing DOT label for %s", path)
	raw, err := strconv.Unquote(match[1])
	require.NoError(t, err)
	name, stats, _ := strings.Cut(raw, "\n")
	marker := "plain"
	switch {
	case strings.HasPrefix(name, "🪴 "):
		marker = "sprout"
	case strings.HasPrefix(name, "🗑️ "):
		marker = "trash"
	}

	var plus, minus int
	for _, count := range strings.Fields(stats) {
		value, err := strconv.Atoi(count)
		require.NoError(t, err)
		if value < 0 {
			minus = -value
		} else {
			plus = value
		}
	}

	if strings.HasSuffix(path, "::tests") {
		// Source and phantom names can match. The phantom ID identifies the
		// correct node even when both carry identical churn.
		source := strings.TrimSuffix(path, "::tests")
		_, sourceID := graphModelLabel(t, dot, mermaid, source)
		id = sourceID + "p"
		require.Contains(t, mermaid, id+`["`+strings.ReplaceAll(raw, "\n", "<br/>")+`"]`)
	} else {
		id = graphModelMermaidID(t, mermaid, strings.ReplaceAll(raw, "\n", "<br/>"))
	}
	return fmt.Sprintf("(marker = %s, plus = %d, minus = %d)", marker, plus, minus), id
}
