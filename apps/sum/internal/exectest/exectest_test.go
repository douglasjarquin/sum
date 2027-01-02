package exectest

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// TestWrittenExecutablesRunWhileOtherGoroutinesFork writes and runs fresh
// executables while other goroutines keep forking. With os.WriteFile in place
// of WriteFile this fails with "text file busy" on Linux.
func TestWrittenExecutablesRunWhileOtherGoroutinesFork(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux refuses to exec a file that another process holds open for writing")
	}
	truePath, err := exec.LookPath("true")
	if err != nil {
		t.Skip("true is unavailable")
	}
	stop := make(chan struct{})
	var forkers sync.WaitGroup
	forkErrs := make(chan error, 4)
	for range 4 {
		forkers.Add(1)
		go func() {
			defer forkers.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				if err := exec.Command(truePath).Run(); err != nil {
					forkErrs <- err
					return
				}
			}
		}()
	}
	defer func() {
		close(stop)
		forkers.Wait()
		close(forkErrs)
		for err := range forkErrs {
			t.Errorf("forker: %v", err)
		}
	}()
	dir := t.TempDir()
	for i := range 200 {
		path := filepath.Join(dir, fmt.Sprintf("fixture-%d", i))
		if err := WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command(path).CombinedOutput(); err != nil {
			t.Fatalf("run fixture %d: %v: %s", i, err, out)
		}
	}
}

// TestTestsWriteExecutablesThroughWriteFile fails when a test in this module
// writes a file with an executable permission bit, or with a mode it cannot
// read as a literal, through os.WriteFile or os.OpenFile instead of WriteFile.
func TestTestsWriteExecutablesThroughWriteFile(t *testing.T) {
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("module root not found at %s: %v", root, err)
	}
	var violations []string
	fset := token.NewFileSet()
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			switch entry.Name() {
			case "node_modules", "testdata", ".git":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || len(call.Args) != 3 {
				return true
			}
			selector, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || (selector.Sel.Name != "WriteFile" && selector.Sel.Name != "OpenFile") {
				return true
			}
			if pkg, ok := selector.X.(*ast.Ident); !ok || pkg.Name != "os" {
				return true
			}
			if mode, ok := literalMode(call.Args[2]); ok && mode&0o111 == 0 {
				return true
			}
			rel, _ := filepath.Rel(root, path)
			violations = append(violations, fmt.Sprintf("%s:%d: os.%s writes a file that may be executed; use exectest.WriteFile", rel, fset.Position(call.Pos()).Line, selector.Sel.Name))
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(violations) > 0 {
		t.Fatalf("a file written in the test process can be made \"text file busy\" by a concurrent fork:\n%s", strings.Join(violations, "\n"))
	}
}

// literalMode reads an integer literal mode, optionally converted with
// os.FileMode or fs.FileMode.
func literalMode(expr ast.Expr) (uint64, bool) {
	if call, ok := expr.(*ast.CallExpr); ok && len(call.Args) == 1 {
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != "FileMode" {
			return 0, false
		}
		expr = call.Args[0]
	}
	lit, ok := expr.(*ast.BasicLit)
	if !ok || lit.Kind != token.INT {
		return 0, false
	}
	mode, err := strconv.ParseUint(lit.Value, 0, 32)
	return mode, err == nil
}
