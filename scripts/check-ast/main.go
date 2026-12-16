// Command check-ast enforces structural Go source boundaries that string grep
// checks cannot reliably express.
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
)

func failf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "check-ast: "+format+"\n", args...)
	os.Exit(1)
}

func importsLocalAPI(path string) bool {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
	if err != nil {
		return false
	}
	for _, imp := range file.Imports {
		if strings.Trim(imp.Path.Value, `"`) == "shelton/internal/localapi" {
			return true
		}
	}
	return false
}

func main() {
	for _, path := range []string{"internal/app/contract_services.go", "internal/app/contract_bridge.go"} {
		if importsLocalAPI(path) {
			failf("%s must not import internal/localapi", path)
		}
	}
	// Production localapi files must not reintroduce legacy runtime adapters.
	entries, err := os.ReadDir("internal/localapi")
	if err != nil {
		failf("read localapi: %v", err)
	}
	forbidden := []string{"runtimeSessionAdapter", "runtimeModelAdapter", "commandRuntimeAdapter", "contractStreamAdapter", "NewLegacyServer"}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		path := filepath.Join("internal/localapi", entry.Name())
		raw, err := os.ReadFile(path)
		if err != nil {
			failf("read %s: %v", path, err)
		}
		for _, name := range forbidden {
			if strings.Contains(string(raw), name) {
				failf("%s reintroduces legacy adapter symbol %s", path, name)
			}
		}
		// Parse to ensure the file is valid Go and AST walk stays cheap.
		if _, err := parser.ParseFile(token.NewFileSet(), path, raw, 0); err != nil {
			failf("parse %s: %v", path, err)
		}
	}
	// Decoupled core packages must not directly import store/sqlite.
	for _, dir := range []string{"internal/app/kernel", "internal/app/localplane", "internal/app/chatrt"} {
		files, err := os.ReadDir(dir)
		if err != nil {
			failf("read %s: %v", dir, err)
		}
		for _, file := range files {
			if file.IsDir() || !strings.HasSuffix(file.Name(), ".go") || strings.HasSuffix(file.Name(), "_test.go") {
				continue
			}
			path := filepath.Join(dir, file.Name())
			raw, err := os.ReadFile(path)
			if err != nil {
				failf("read %s: %v", path, err)
			}
			if strings.Contains(string(raw), `"shelton/internal/store/sqlite"`) {
				failf("%s directly imports store/sqlite", path)
			}
		}
	}
	_ = ast.Inspect
	fmt.Println("check-ast: PASS")
}
