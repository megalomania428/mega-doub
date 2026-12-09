// cspell:ignore doub fset

// Package literals finds string literals with the default name of the product in the Go
// files of a module tree. Its code is shared by the tests of the modules golang and
// engine: a test cannot make the go test cache key include the files of another module.
package literals

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
)

// modulePath is the part of the paths of the Go modules that may hold the default name.
const modulePath = "megalomania428/mega-doub"

// Finding is a string literal with the default name.
type Finding struct {
	// Position is where the literal starts.
	Position token.Position
	// Literal is the literal as it is written in the source.
	Literal string
}

// String describes the finding for a test failure.
func (f Finding) String() string {
	return fmt.Sprintf("%s: the string literal %s holds the name of the product, take it "+
		"from package project", f.Position, f.Literal)
}

// Result is what Scan found in a tree.
type Result struct {
	// Findings are the literals with the name.
	Findings []Finding
	// Errors are the files that could not be parsed and the literals that could not be
	// unquoted; the scan goes on after them.
	Errors []error
}

// hasName reports whether the value of a string literal holds the default name in any
// case, apart from the paths of the Go modules.
func hasName(value string) bool {
	value = strings.ToLower(strings.ReplaceAll(value, modulePath, ""))
	return strings.Contains(value, "mega-doub") || strings.Contains(value, "mega_doub")
}

// Scan checks every Go file of the tree at root except the tests, the directories in
// skip with everything below them, and the directories that go does not build: vendor,
// testdata and those starting with a dot or an underscore, apart from root itself, which
// may start with a dot. A tree without Go files is an error: the root is then wrong and
// the check would pass with nothing checked.
func Scan(root string, skip ...string) (Result, error) {
	var result Result
	skipped := make(map[string]bool, len(skip))
	for _, dir := range skip {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return result, err
		}
		skipped[abs] = true
	}
	files := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			abs, err := filepath.Abs(path)
			if err != nil {
				return err
			}
			if skipped[abs] {
				return filepath.SkipDir
			}
			name := d.Name()
			if path != root && (name == "vendor" || name == "testdata" ||
				strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		files++
		checkFile(path, &result)
		return nil
	})
	if err != nil {
		return result, fmt.Errorf("walk %s: %w", root, err)
	}
	if files == 0 {
		return result, fmt.Errorf("no Go files in %s", root)
	}
	return result, nil
}

// checkFile adds to result every string literal of the file path with the default name,
// but not the import paths: a third-party package may have the name in its path.
func checkFile(path string, result *Result) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		result.Errors = append(result.Errors, fmt.Errorf("parse %s: %w", path, err))
		return
	}
	ast.Inspect(file, func(n ast.Node) bool {
		if _, ok := n.(*ast.ImportSpec); ok {
			return false
		}
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		value, err := strconv.Unquote(lit.Value)
		if err != nil {
			result.Errors = append(result.Errors,
				fmt.Errorf("%s: unquote %s: %w", fset.Position(lit.Pos()), lit.Value, err))
			return true
		}
		if hasName(value) {
			result.Findings = append(result.Findings,
				Finding{Position: fset.Position(lit.Pos()), Literal: lit.Value})
		}
		return true
	})
}
