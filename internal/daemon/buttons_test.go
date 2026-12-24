package daemon

import (
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// A button's data starts with a code that says what it does. onCallback looks
// at them in more than one switch, so the compiler doesn't notice when two
// buttons share one: the first switch would take both.
func TestButtonCodes(t *testing.T) {
	pkgs, err := parser.ParseDir(token.NewFileSet(), ".", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	text := func(e ast.Expr) string {
		if l, ok := e.(*ast.BasicLit); ok && l.Kind == token.STRING {
			s, _ := strconv.Unquote(l.Value)
			return s
		}
		return ""
	}
	handled, made := map[string]int{}, map[string]bool{}
	codeRE := regexp.MustCompile(`^([a-z]{1,3})(?::|$)`)
	for name, f := range pkgs["daemon"].Files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				if n.Name.Name != "onCallback" {
					break
				}
				ast.Inspect(n, func(n ast.Node) bool {
					switch n := n.(type) {
					case *ast.CaseClause:
						for _, e := range n.List {
							if c := text(e); c != "" {
								handled[c]++
							}
						}
					case *ast.IfStmt: // if parts[0] == "mr"
						if b, ok := n.Cond.(*ast.BinaryExpr); ok && b.Op == token.EQL && text(b.Y) != "" {
							if _, ok := handled[text(b.Y)]; !ok {
								handled[text(b.Y)] = 0 // also seen inside a case, so it isn't counted
							}
						}
					}
					return true
				})
			case *ast.CallExpr:
				var data ast.Expr
				if id, ok := n.Fun.(*ast.Ident); ok && id.Name == "button" && len(n.Args) == 2 {
					data = n.Args[1]
				} else if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "itemData" {
					if c := text(n.Args[0]); c != "" {
						made[c] = true
					}
					break
				} else {
					break
				}
				for { // the leftmost part of "s:"+s.scope()
					b, ok := data.(*ast.BinaryExpr)
					if !ok {
						break
					}
					data = b.X
				}
				if c, ok := data.(*ast.CallExpr); ok && len(c.Args) > 0 { // fmt.Sprintf("ls:%s", …)
					data = c.Args[0]
				}
				if m := codeRE.FindStringSubmatch(text(data)); m != nil {
					made[m[1]] = true
				}
			}
			return true
		})
	}
	if len(handled) < 40 || len(made) < 40 {
		t.Fatalf("found only %d handled codes and %d buttons", len(handled), len(made))
	}
	for c, n := range handled {
		if n > 1 {
			t.Errorf("onCallback handles %q %d times; only the first counts", c, n)
		}
	}
	for c := range made {
		if _, ok := handled[c]; !ok {
			t.Errorf("nothing handles the button code %q", c)
		}
	}
}
