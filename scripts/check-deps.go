// Command check-deps enforces layer direction and isolation rules for the
// modular monolith. It deliberately does not rely on a file allowlist.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
)

type listPackage struct {
	ImportPath string
	Imports    []string
}

func failf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "check-deps: "+format+"\n", args...)
	os.Exit(1)
}

func main() {
	cmd := exec.Command("go", "list", "-json", "./internal/...")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		failf("go list failed: %v\n%s", err, stderr.String())
	}
	dec := json.NewDecoder(&stdout)
	failed := false
	for dec.More() {
		var pkg listPackage
		if err := dec.Decode(&pkg); err != nil {
			failf("decode go list: %v", err)
		}
		imports := append([]string(nil), pkg.Imports...)
		sort.Strings(imports)
		isAppSub := strings.HasPrefix(pkg.ImportPath, "shelton/internal/app/")
		isDomain := false
		for _, prefix := range []string{
			"shelton/internal/agent", "shelton/internal/session", "shelton/internal/tool",
			"shelton/internal/gateway", "shelton/internal/contract", "shelton/internal/model",
		} {
			if pkg.ImportPath == prefix || strings.HasPrefix(pkg.ImportPath, prefix+"/") {
				isDomain = true
				break
			}
		}
		isToolOrMCP := pkg.ImportPath == "shelton/internal/tool" ||
			strings.HasPrefix(pkg.ImportPath, "shelton/internal/tool/") ||
			pkg.ImportPath == "shelton/internal/mcp" ||
			strings.HasPrefix(pkg.ImportPath, "shelton/internal/mcp/")
		isDecoupledCore := false
		for _, prefix := range []string{
			"shelton/internal/app/kernel", "shelton/internal/app/sessionregistry",
			"shelton/internal/app/toolruntime", "shelton/internal/app/sessionlifecycle",
			"shelton/internal/app/agentops", "shelton/internal/app/cronrt",
			"shelton/internal/app/gatewaycp", "shelton/internal/app/chatrt",
			"shelton/internal/app/localplane", "shelton/internal/app/ops/telemetry",
		} {
			if pkg.ImportPath == prefix || strings.HasPrefix(pkg.ImportPath, prefix+"/") {
				isDecoupledCore = true
				break
			}
		}
		for _, imp := range imports {
			if !strings.HasPrefix(imp, "shelton/internal/") {
				continue
			}
			if isAppSub && imp == "shelton/internal/app" {
				failf("%s must not import internal/app", pkg.ImportPath)
				failed = true
			}
			if isAppSub && imp == "shelton/internal/localapi" {
				failf("core subpackage %s must not import localapi", pkg.ImportPath)
				failed = true
			}
			if pkg.ImportPath == "shelton/internal/localapi" && (imp == "shelton/internal/app" || strings.HasPrefix(imp, "shelton/internal/app/")) {
				failf("localapi must not import internal/app implementations")
				failed = true
			}
			if isDomain && imp == "shelton/internal/store/sqlite" {
				failf("domain package %s must not import store/sqlite", pkg.ImportPath)
				failed = true
			}
			if isDecoupledCore && imp == "shelton/internal/store/sqlite" {
				failf("decoupled core package %s must not import store/sqlite", pkg.ImportPath)
				failed = true
			}
			if isToolOrMCP && imp == "shelton/internal/approval" {
				failf("tool/MCP package %s must not import approval; policy owns decisions", pkg.ImportPath)
				failed = true
			}
			if pkg.ImportPath == "shelton/internal/policy" &&
				(imp == "shelton/internal/approval" || imp == "shelton/internal/tool" ||
					imp == "shelton/internal/app" || strings.HasPrefix(imp, "shelton/internal/app/")) {
				failf("policy package %s must remain independent of approval/tool/app", pkg.ImportPath)
				failed = true
			}
			if pkg.ImportPath == "shelton/internal/approval" &&
				(imp == "shelton/internal/tool" || strings.HasPrefix(imp, "shelton/internal/tool/")) {
				failf("approval package %s must not import tool", pkg.ImportPath)
				failed = true
			}
		}
		if pkg.ImportPath == "shelton/internal/app/agentops" {
			// Keep the execution factory as the only producer of runners; this
			// package should not import localapi either (caught above).
		}
	}
	if failed {
		os.Exit(1)
	}
	fmt.Println("check-deps: PASS")
}
