package otelsetup

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Core counterpart of the Enterprise TestNoSemconvLiteralsInCode (jyx.168,
// jyx.170), which covered this code while it lived in otelexport: GenAI and
// MCP semantic-convention names come from the Weaver registry and the
// mapping, never from string literals here.
func TestNoSemconvLiteralsInCode(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	checked := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		checked++
		ast.Inspect(file, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			if strings.Contains(s, "gen_ai.") || strings.HasPrefix(s, "mcp.") {
				t.Errorf("%s: semconv literal %q; use the registry", fset.Position(lit.Pos()), s)
			}
			return true
		})
	}
	if checked == 0 {
		t.Fatal("no sources checked")
	}
}
