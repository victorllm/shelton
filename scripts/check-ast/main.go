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
	"sort"
	"strings"
)

func failf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "check-ast: "+format+"\n", args...)
	os.Exit(1)
}

func parseFile(path string) *ast.File {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		failf("parse %s: %v", path, err)
	}
	return file
}

func importPaths(file *ast.File) map[string]bool {
	out := make(map[string]bool)
	for _, imp := range file.Imports {
		out[strings.Trim(imp.Path.Value, `"`)] = true
	}
	return out
}

func allGoFiles(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		failf("read %s: %v", dir, err)
	}
	var files []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		files = append(files, filepath.Join(dir, entry.Name()))
	}
	return files
}

func main() {
	// contract service implementations must not depend on HTTP adapter types.
	for _, path := range []string{"internal/app/contract_services.go"} {
		if _, err := os.Stat(path); err == nil {
			if importPaths(parseFile(path))["shelton/internal/localapi"] {
				failf("%s must not import internal/localapi", path)
			}
		}
	}
	// Production localapi files must not reintroduce legacy runtime adapters.
	forbidden := []string{"runtimeSessionAdapter", "runtimeModelAdapter", "commandRuntimeAdapter", "contractStreamAdapter", "NewLegacyServer"}
	for _, path := range allGoFiles("internal/localapi") {
		file := parseFile(path)
		ast.Inspect(file, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if !ok {
				return true
			}
			for _, name := range forbidden {
				if id.Name == name {
					failf("%s reintroduces legacy adapter symbol %s", path, name)
				}
			}
			return true
		})
	}
	// Decoupled core packages must not directly import store/sqlite. The list is
	// expanded as packages become decoupled; kernel/localplane/chatrt are frozen.
	decoupled := []string{"internal/app/kernel", "internal/app/localplane", "internal/app/chatrt"}
	for _, dir := range decoupled {
		for _, path := range allGoFiles(dir) {
			if importPaths(parseFile(path))["shelton/internal/store/sqlite"] {
				failf("%s directly imports store/sqlite", path)
			}
		}
	}
	// Kernel Runtime must not depend on app composition or entry/background packages.
	for _, forbidden := range []string{"shelton/internal/app", "shelton/internal/localapi", "shelton/internal/gateway", "shelton/internal/dashboard", "shelton/internal/cron", "shelton/internal/subagent"} {
		for _, path := range allGoFiles("internal/app/kernel") {
			if importPaths(parseFile(path))[forbidden] {
				failf("%s must not import %s", path, forbidden)
			}
		}
	}
	// No core subpackage may import the HTTP adapter package.
	for _, dir := range []string{"internal/app/agentops", "internal/app/chatrt", "internal/app/gatewaycp", "internal/app/kernel", "internal/app/localplane", "internal/app/ops", "internal/app/ops/backup", "internal/app/ops/telemetry", "internal/app/sessionadmin", "internal/app/sessiontitles"} {
		if _, err := os.Stat(dir); err != nil {
			continue
		}
		for _, path := range allGoFiles(dir) {
			if importPaths(parseFile(path))["shelton/internal/localapi"] {
				failf("%s must not import internal/localapi", path)
			}
		}
	}
	// Policy V2: tools and MCP wrappers must not depend on the approval UI,
	// and no production code may consult removed tool-local policy markers.
	for _, dir := range []string{"internal/tool", "internal/mcp"} {
		_ = filepath.WalkDir(dir, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return walkErr
			}
			file := parseFile(path)
			if importPaths(file)["shelton/internal/approval"] {
				failf("%s imports internal/approval; tools must describe facts only", path)
			}
			ast.Inspect(file, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				ident, ok := sel.X.(*ast.Ident)
				if !ok {
					return true
				}
				if ident.Name == "policy" && (sel.Sel.Name == "Evaluated" || sel.Sel.Name == "WithEvaluated") {
					failf("%s uses removed tool-local policy marker %s", path, sel.Sel.Name)
				}
				if ident.Name == "approval" && (sel.Sel.Name == "Broker" || sel.Sel.Name == "RequestTool") {
					failf("%s uses removed approval policy symbol %s", path, sel.Sel.Name)
				}
				return true
			})
			return nil
		})
	}

	// Every concrete Tool implementation must declare immutable policy facts
	// and implement Prepare. Detect implementations by the Tool method set.
	methodSets := map[string]map[string]string{}
	for _, dir := range []string{"internal/tool/builtin", "internal/mcp", "internal/tool/tooltest"} {
		_ = filepath.WalkDir(dir, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return walkErr
			}
			file := parseFile(path)
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Recv == nil || len(fn.Recv.List) == 0 {
					continue
				}
				recv := receiverBaseName(fn.Recv.List[0].Type)
				if recv == "" {
					continue
				}
				if methodSets[recv] == nil {
					methodSets[recv] = map[string]string{}
				}
				methodSets[recv][fn.Name.Name] = path
			}
			return nil
		})
	}
	receivers := make([]string, 0, len(methodSets))
	for recv := range methodSets {
		receivers = append(receivers, recv)
	}
	sort.Strings(receivers)
	for _, recv := range receivers {
		methods := methodSets[recv]
		if methods["Name"] == "" || methods["Schema"] == "" || methods["Execute"] == "" {
			continue
		}
		if methods["PolicyDescriptor"] == "" {
			failf("tool implementation %s (%s) does not implement PolicyDescriptor()", recv, methods["Name"])
		}
		if methods["Prepare"] == "" {
			failf("tool implementation %s (%s) does not implement Prepare()", recv, methods["Name"])
		}
	}

	fmt.Println("check-ast: PASS")
}

func receiverBaseName(expr ast.Expr) string {
	switch value := expr.(type) {
	case *ast.StarExpr:
		return receiverBaseName(value.X)
	case *ast.Ident:
		return value.Name
	case *ast.IndexExpr:
		return receiverBaseName(value.X)
	case *ast.IndexListExpr:
		return receiverBaseName(value.X)
	default:
		return ""
	}
}
