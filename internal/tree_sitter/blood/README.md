# tree-sitter Blood

Vendored from [Anomaly's Blood repository](https://github.com/anomalyco/blood)
at commit `65744ac492e75af34bee8e8b21af64e7d389403b` under the MIT license.

From `editors/tree-sitter` at that revision, run
`tree-sitter generate --abi 14` with Tree-sitter CLI 0.27.1. Copy
`src/parser.c`, `src/scanner.c`, and `src/tree_sitter/*.h` here and
preserve the repository's LICENSE. ABI 14 matches Clarity's Go runtime.
Normal builds use CGO and the vendored files.
