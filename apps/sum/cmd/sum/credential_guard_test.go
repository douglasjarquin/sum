package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCmdDoesNotDuplicateCredentialSHA256Validator(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		src, err := os.ReadFile(entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		if dup := findDuplicateSHA256Validator(entry.Name(), string(src)); dup != "" {
			t.Errorf("%s defines %s; use engine.ValidCredentialSHA256 instead of duplicating the 64-hex SHA-256 validator.", filepath.ToSlash(entry.Name()), dup)
		}
	}
}

func TestDuplicateSHA256ValidatorCheckCatchesPastMistake(t *testing.T) {
	pastMistake := `package main
func validExecutionCredentialSHA256(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, r := range value {
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f') {
			return false
		}
	}
	return true
}
`
	if dup := findDuplicateSHA256Validator("engine.go", pastMistake); dup != "validExecutionCredentialSHA256" {
		t.Fatalf("expected past mistake to be flagged, got %q", dup)
	}
}

func findDuplicateSHA256Validator(filename, src string) string {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filename, src, 0)
	if err != nil {
		return ""
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name == nil || fn.Body == nil {
			continue
		}
		var hasLen64, hasHexDigits bool
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok {
				if lit.Kind == token.INT && lit.Value == "64" {
					hasLen64 = true
				}
				if lit.Kind == token.CHAR && lit.Value == "'f'" {
					hasHexDigits = true
				}
			}
			return true
		})
		if hasLen64 && hasHexDigits && strings.Contains(strings.ToLower(fn.Name.Name), "sha256") {
			return fn.Name.Name
		}
	}
	return ""
}
