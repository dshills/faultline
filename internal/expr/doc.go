// Package expr implements the Twin IR expression and statement language
// (SPEC.md §6.8.2): rewriting the surface syntax to Go syntax, parsing with
// go/parser, the AST allow-list that is the security boundary between IR
// text and generated code (§7.1), name resolution, and type checking into
// the typed AST (tast.go) consumed by code generation.
package expr
