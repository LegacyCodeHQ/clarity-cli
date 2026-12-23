# Clarity v0.36.0

Clarity now analyzes Blood source files, keeps dependency resolution consistent
when you narrow a graph's scope, and ships updated watch viewer dependencies.

## Blood support

Clarity uses Anomaly's Tree-sitter grammar to find cross-file references in
`.blood` files and recognize test files. You can analyze a working tree or a
historical commit without installing Blood.

Blood starts at **Basic Tests** maturity. Analysis covers references that can
be resolved from source declarations. Generated declarations and method calls
that require receiver-type inference are outside the current analysis.

## Graph correctness

Scoped graphs resolve dependencies against the full snapshot before filtering
the visible files. Selecting a smaller set of files preserves the dependency
meaning established by the rest of the project.

## Security and dependencies

- Release binaries are built with Go 1.26.12, which fixes
  [GO-2026-7052](https://pkg.go.dev/vuln/GO-2026-7052) in the Go standard library.
- The watch viewer dependencies include Vite 8.4.4, es-toolkit 1.54.0, and
  DOMPurify 3.5.2.
