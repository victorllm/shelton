// Command check-deps enforces the approved internal/app dependency graph.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

type listPackage struct {
	ImportPath string
	Imports    []string
}

type allowConfig struct {
	Allowed  map[string][]string `json:"allowed"`
	Wrappers []string            `json:"wrappers"`
}

func main() {
	manifest, err := os.ReadFile("scripts/app-deps-allow.json")
	if err != nil {
		fmt.Fprintf(os.Stderr, "check-deps: read manifest: %v\n", err)
		os.Exit(1)
	}
	var allow allowConfig
	if err := json.Unmarshal(manifest, &allow); err != nil {
		fmt.Fprintf(os.Stderr, "check-deps: decode manifest: %v\n", err)
		os.Exit(1)
	}
	allowed := make(map[string]map[string]bool, len(allow.Allowed))
	for pkg, imports := range allow.Allowed {
		set := make(map[string]bool, len(imports))
		for _, imp := range imports {
			set[imp] = true
		}
		allowed[pkg] = set
	}
	wrapperSet := make(map[string]bool, len(allow.Wrappers))
	for _, name := range allow.Wrappers {
		wrapperSet[name] = true
	}

	cmd := exec.Command("go", "list", "-json", "./internal/app/...")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "check-deps: go list failed: %v\n%s", err, stderr.String())
		os.Exit(1)
	}
	dec := json.NewDecoder(&stdout)
	failed := false
	seen := make(map[string]bool)
	for dec.More() {
		var pkg listPackage
		if err := dec.Decode(&pkg); err != nil {
			fmt.Fprintf(os.Stderr, "check-deps: decode go list: %v\n", err)
			os.Exit(1)
		}
		if !strings.HasPrefix(pkg.ImportPath, "shelton/internal/app/") {
			continue
		}
		seen[pkg.ImportPath] = true
		expected, ok := allowed[pkg.ImportPath]
		if !ok {
			fmt.Fprintf(os.Stderr, "check-deps: package %s is not in the dependency manifest\n", pkg.ImportPath)
			failed = true
			continue
		}
		imports := append([]string(nil), pkg.Imports...)
		sort.Strings(imports)
		for _, imp := range imports {
			if !strings.HasPrefix(imp, "shelton/internal/") {
				continue
			}
			if imp == "shelton/internal/app" {
				fmt.Fprintf(os.Stderr, "check-deps: %s must not import internal/app\n", pkg.ImportPath)
				failed = true
				continue
			}
			if imp == "shelton/internal/localapi" {
				fmt.Fprintf(os.Stderr, "check-deps: core subpackage %s must not import localapi\n", pkg.ImportPath)
				failed = true
				continue
			}
			if imp != pkg.ImportPath && strings.HasPrefix(imp, "shelton/internal/app/") && !expected[imp] {
				fmt.Fprintf(os.Stderr, "check-deps: unapproved internal/app edge %s -> %s\n", pkg.ImportPath, imp)
				failed = true
				continue
			}
			if !expected[imp] {
				fmt.Fprintf(os.Stderr, "check-deps: unapproved dependency %s -> %s\n", pkg.ImportPath, imp)
				failed = true
			}
		}
	}
	for pkg := range allowed {
		if !seen[pkg] {
			fmt.Fprintf(os.Stderr, "check-deps: manifest package not found: %s\n", pkg)
			failed = true
		}
	}
	entries, err := filepath.Glob("internal/app/*_compat.go")
	if err != nil {
		fmt.Fprintf(os.Stderr, "check-deps: glob wrappers: %v\n", err)
		os.Exit(1)
	}
	for _, entry := range entries {
		name := filepath.Base(entry)
		if !wrapperSet[name] {
			fmt.Fprintf(os.Stderr, "check-deps: unapproved compatibility wrapper %s\n", entry)
			failed = true
		}
	}
	if failed {
		os.Exit(1)
	}
	fmt.Println("check-deps: PASS")
}
