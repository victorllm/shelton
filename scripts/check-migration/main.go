// Command check-migration enforces the internal/app allowed-file allowlist and
// wrapper burn-down manifest.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type appFiles struct {
	Allowed         []string `json:"allowed"`
	Forbidden       []string `json:"forbidden"`
	RemovedWrappers []string `json:"removed_wrappers"`
}

type depsAllow struct {
	Wrappers []string `json:"wrappers"`
}

func main() {
	raw, err := os.ReadFile("scripts/app-files-allow.json")
	if err != nil {
		fmt.Fprintf(os.Stderr, "check-migration: read allowlist: %v\n", err)
		os.Exit(1)
	}
	var app appFiles
	if err := json.Unmarshal(raw, &app); err != nil {
		fmt.Fprintf(os.Stderr, "check-migration: decode allowlist: %v\n", err)
		os.Exit(1)
	}
	rawDeps, err := os.ReadFile("scripts/app-deps-allow.json")
	if err != nil {
		fmt.Fprintf(os.Stderr, "check-migration: read deps manifest: %v\n", err)
		os.Exit(1)
	}
	var deps depsAllow
	if err := json.Unmarshal(rawDeps, &deps); err != nil {
		fmt.Fprintf(os.Stderr, "check-migration: decode deps manifest: %v\n", err)
		os.Exit(1)
	}
	allowed := make(map[string]bool, len(app.Allowed))
	for _, name := range app.Allowed {
		allowed[name] = true
	}
	forbidden := make(map[string]bool, len(app.Forbidden))
	for _, name := range app.Forbidden {
		forbidden[name] = true
	}
	removedWrappers := make(map[string]bool, len(app.RemovedWrappers))
	for _, name := range app.RemovedWrappers {
		removedWrappers[name] = true
	}
	failed := false
	entries, err := os.ReadDir("internal/app")
	if err != nil {
		fmt.Fprintf(os.Stderr, "check-migration: read internal/app: %v\n", err)
		os.Exit(1)
	}
	var actual []string
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		name := entry.Name()
		actual = append(actual, name)
		if forbidden[name] {
			fmt.Fprintf(os.Stderr, "check-migration: forbidden app file exists: %s\n", name)
			failed = true
		}
		if !allowed[name] {
			fmt.Fprintf(os.Stderr, "check-migration: unregistered internal/app file: %s\n", name)
			failed = true
		}
		if removedWrappers[name] {
			fmt.Fprintf(os.Stderr, "check-migration: removed wrapper reappeared: %s\n", name)
			failed = true
		}
	}
	sort.Strings(actual)
	wrapperSet := make(map[string]bool, len(deps.Wrappers))
	for _, name := range deps.Wrappers {
		wrapperSet[name] = true
		if !allowed[name] {
			fmt.Fprintf(os.Stderr, "check-migration: wrapper not in app allowlist: %s\n", name)
			failed = true
		}
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), "_compat.go") && !wrapperSet[entry.Name()] {
			fmt.Fprintf(os.Stderr, "check-migration: unregistered compat wrapper: %s\n", entry.Name())
			failed = true
		}
	}
	if failed {
		os.Exit(1)
	}
	_ = filepath.Separator
	fmt.Println("check-migration: PASS")
}
