// Command check-deps enforces the approved internal/app package dependency graph.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type listPackage struct {
	ImportPath string
	Imports    []string
}

func main() {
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
	allowedAppEdges := map[string]string{
		"shelton/internal/app/sessionadmin": "shelton/internal/app/ops/backup",
		"shelton/internal/app/ops":          "shelton/internal/app/ops/backup",
	}
	for dec.More() {
		var pkg listPackage
		if err := dec.Decode(&pkg); err != nil {
			fmt.Fprintf(os.Stderr, "check-deps: decode go list: %v\n", err)
			os.Exit(1)
		}
		isSubpkg := strings.HasPrefix(pkg.ImportPath, "shelton/internal/app/")
		for _, imp := range pkg.Imports {
			if isSubpkg && imp == "shelton/internal/app" {
				fmt.Fprintf(os.Stderr, "check-deps: %s must not import internal/app\n", pkg.ImportPath)
				failed = true
			}
			if isSubpkg && imp == "shelton/internal/localapi" {
				fmt.Fprintf(os.Stderr, "check-deps: core subpackage %s must not import localapi\n", pkg.ImportPath)
				failed = true
			}
			if isSubpkg && strings.HasPrefix(imp, "shelton/internal/app/") && imp != pkg.ImportPath {
				if allowedAppEdges[pkg.ImportPath] != imp {
					fmt.Fprintf(os.Stderr, "check-deps: unapproved internal/app edge %s -> %s\n", pkg.ImportPath, imp)
					failed = true
				}
			}
		}
	}
	// Temporary compatibility wrappers are frozen until explicitly removed by a
	// migration task; adding new wrapper files requires updating this allowlist.
	allowedWrappers := map[string]bool{
		"ops_compat.go":           true,
		"sessionadmin_compat.go":  true,
		"sessiontitles_compat.go": true,
		"gatewaycp_compat.go":     true,
		"chatrt_compat.go":        true,
		"localplane_compat.go":    true,
		"agentops_compat.go":      true,
		"kernel_compat.go":        true,
	}
	entries, err := filepath.Glob("internal/app/*_compat.go")
	if err != nil {
		fmt.Fprintf(os.Stderr, "check-deps: glob wrappers: %v\n", err)
		os.Exit(1)
	}
	for _, entry := range entries {
		name := filepath.Base(entry)
		if !allowedWrappers[name] {
			fmt.Fprintf(os.Stderr, "check-deps: unapproved compatibility wrapper %s\n", entry)
			failed = true
		}
	}
	if failed {
		os.Exit(1)
	}
	fmt.Println("check-deps: PASS")
}
