package blood

import (
	"bytes"
	"context"
	"strings"
	"sync"

	tree_sitter_blood "github.com/LegacyCodeHQ/clarity/internal/tree_sitter/blood"
	sitter "github.com/smacker/go-tree-sitter"
)

type declaration struct {
	name      string
	namespace string
	ownerType bool
	companion bool
	private   bool
	test      bool
	refs      []string
}

var language = tree_sitter_blood.GetLanguage()

var parsers = sync.Pool{New: func() any {
	parser := sitter.NewParser()
	parser.SetLanguage(language)
	return parser
}}

func containsTests(source []byte) bool {
	if !bytes.Contains(source, []byte("test")) && !bytes.Contains(source, []byte("prop")) {
		return false
	}
	tree, err := parseTree(source)
	if err != nil {
		return false
	}
	defer tree.Close()
	for _, node := range children(tree.RootNode()) {
		if node.Type() == "test_item" && !node.HasError() {
			return true
		}
	}
	return false
}

func parseTree(source []byte) (*sitter.Tree, error) {
	parser, _ := parsers.Get().(*sitter.Parser)
	defer parsers.Put(parser)
	return parser.ParseCtx(context.Background(), nil, source)
}

func parseDeclarations(source []byte) ([]declaration, error) {
	tree, err := parseTree(source)
	if err != nil {
		return nil, err
	}
	defer tree.Close()

	var declarations []declaration
	var namespace string
	for _, node := range children(tree.RootNode()) {
		switch node.Type() {
		case "namespace_item":
			namespace = names(node, "", source)
		case "fn_item", "struct_item", "enum_item", "const_item", "type_item",
			"test_item", "service_item", "layer_item", "bundle_item", "trait_item", "impl_item":
			item := declaration{namespace: namespace, test: node.Type() == "test_item"}
			if !item.test {
				item.name = names(node, "name", source)
			}
			switch node.Type() {
			case "struct_item", "enum_item", "service_item":
				item.ownerType = true
				item.companion = true
			case "trait_item", "type_item":
				item.ownerType = true
			case "fn_item", "const_item", "layer_item":
				item.companion = true
			}
			for _, child := range children(node) {
				if child.Type() == "visibility" {
					item.private = child.Content(source) == "priv"
				}
			}
			item.refs = references(node, source)
			declarations = append(declarations, item)
		}
	}
	return declarations, nil
}

func references(node *sitter.Node, source []byte) []string {
	// Ignore potentially shadowed references anywhere in the item. This can
	// miss calls outside the binding's scope, but avoids speculative edges.
	locals := make(map[string]bool)
	collectBindings(node, source, locals)

	var refs []string
	seen := make(map[string]bool)
	add := func(name string) {
		head, _, _ := strings.Cut(name, ".")
		if name != "" && !locals[head] && !seen[name] {
			seen[name] = true
			refs = append(refs, name)
		}
	}
	collectReferences(node, source, add)
	return refs
}

func collectBindings(node *sitter.Node, source []byte, locals map[string]bool) {
	switch node.Type() {
	case "parameter", "closure_parameter", "block_params", "type_parameter", "loop_state", "let_member":
		for _, child := range children(node) {
			if isIdentifier(child) {
				locals[identifier(child, source)] = true
			}
		}
	case "binary_expr":
		for i := range int(node.ChildCount()) {
			if node.Child(i).Type() == "is" {
				collectPatternBindings(node.ChildByFieldName("right"), source, locals)
				break
			}
		}
	}
	if pattern := node.ChildByFieldName("pattern"); pattern != nil {
		collectPatternBindings(pattern, source, locals)
	}
	for _, child := range children(node) {
		collectBindings(child, source, locals)
	}
}

func collectPatternBindings(node *sitter.Node, source []byte, locals map[string]bool) {
	if node == nil {
		return
	}
	switch node.Type() {
	case "path":
		if node.NamedChildCount() == 1 {
			locals[referencePath(node, source)] = true
		}
	case "field_initializer":
		if value := node.ChildByFieldName("value"); value != nil {
			collectPatternBindings(value, source, locals)
		} else {
			locals[names(node, "name", source)] = true
		}
	case "call_expr", "generic_call_expr", "construct_expr":
		for _, child := range children(node) {
			if child.Type() == "argument" || child.Type() == "field_initializer" {
				collectPatternBindings(child, source, locals)
			}
		}
	case "member_expr", "applied_member_expr", "implicit_variant", "type_path", "type_arguments":
		return
	default:
		for _, child := range children(node) {
			collectPatternBindings(child, source, locals)
		}
	}
}

func collectReferences(node *sitter.Node, source []byte, add func(string)) {
	if node.IsMissing() || node.IsError() {
		return
	}
	switch node.Type() {
	case "path", "type_path", "member_expr", "applied_member_expr":
		if name := referencePath(node, source); name != "" {
			add(name)
			// The chain produces one edge candidate. Its generic arguments
			// are independent references.
			collectTypeArguments(node, source, add)
			return
		}
	case "attribute":
		add(names(node, "", source))
	case "interpolation_name":
		add(strings.TrimPrefix(node.Content(source), "$"))
	case "field_initializer":
		if node.ChildByFieldName("value") == nil {
			add(names(node, "name", source))
		}
	case "brace_list":
		var parts []string
		for i := range int(node.ChildCount()) {
			child := node.Child(i)
			if isIdentifier(child) {
				parts = append(parts, identifier(child, source))
			} else if child.Type() != "." && !child.IsExtra() {
				add(strings.Join(parts, "."))
				parts = parts[:0]
			}
		}
	}
	for _, child := range children(node) {
		collectReferences(child, source, add)
	}
}

func collectTypeArguments(node *sitter.Node, source []byte, add func(string)) {
	for _, child := range children(node) {
		switch child.Type() {
		case "type_arguments":
			collectReferences(child, source, add)
		case "type_segment", "member_expr", "applied_member_expr", "primary":
			collectTypeArguments(child, source, add)
		}
	}
}

func referencePath(node *sitter.Node, source []byte) string {
	if node == nil || node.IsMissing() || node.HasError() {
		return ""
	}
	switch node.Type() {
	case "primary":
		return referencePath(node.NamedChild(0), source)
	case "member_expr", "applied_member_expr":
		object := referencePath(node.ChildByFieldName("object"), source)
		member := node.ChildByFieldName("property")
		if object != "" && isIdentifier(member) {
			return object + "." + identifier(member, source)
		}
	case "path", "type_path":
		var parts []string
		for _, segment := range children(node) {
			if segment.Type() == "path_segment" || segment.Type() == "type_segment" {
				parts = append(parts, names(segment, "", source))
			}
		}
		return strings.Join(parts, ".")
	}
	return ""
}

func names(node *sitter.Node, field string, source []byte) string {
	var parts []string
	for i := range int(node.ChildCount()) {
		child := node.Child(i)
		if isIdentifier(child) && (field == "" || node.FieldNameForChild(i) == field) {
			parts = append(parts, identifier(child, source))
		}
	}
	return strings.Join(parts, ".")
}

func isIdentifier(node *sitter.Node) bool {
	return node != nil && !node.IsMissing() && (node.Type() == "identifier" || node.Type() == "raw_identifier")
}

func identifier(node *sitter.Node, source []byte) string {
	return strings.TrimPrefix(node.Content(source), "r#")
}

func children(node *sitter.Node) []*sitter.Node {
	result := make([]*sitter.Node, 0, node.NamedChildCount())
	for i := range int(node.NamedChildCount()) {
		child := node.NamedChild(i)
		if !child.IsExtra() {
			result = append(result, child)
		}
	}
	return result
}
