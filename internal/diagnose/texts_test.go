package diagnose

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Every text these packages send has to be a t('…') of the UI, or it stays English there.
func TestTextsAreKnownToTheUI(t *testing.T) {
	ui, err := os.ReadFile("../../web/src/lib/diagnose.ts")
	if err != nil {
		t.Skip("no UI sources here")
	}
	code := strings.NewReplacer(`\'`, `'`).Replace(string(ui))
	// The argument that is a text, by function.
	at := map[string]int{"M": 0, "ev": 0, "link": 1, "call": 3}
	files, _ := filepath.Glob("*.go")
	more, _ := filepath.Glob("*/*.go")
	seen := 0
	for _, f := range append(files, more...) {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		tree, err := parser.ParseFile(token.NewFileSet(), f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(tree, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			name := ""
			switch fn := c.Fun.(type) {
			case *ast.Ident:
				name = fn.Name
			case *ast.SelectorExpr:
				name = fn.Sel.Name
			}
			i, ok := at[name]
			if !ok || i >= len(c.Args) {
				return true
			}
			lit, ok := c.Args[i].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			text, _ := strconv.Unquote(lit.Value)
			seen++
			if !strings.Contains(code, "t('"+text+"')") {
				t.Errorf("%s: web/src/lib/diagnose.ts lacks t('%s')", f, strings.ReplaceAll(text, "'", `\'`))
			}
			return true
		})
	}
	if seen < 100 {
		t.Errorf("only %d texts found", seen)
	}
}
