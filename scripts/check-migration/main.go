// Command check-migration enforces coupling-oriented architecture rules
// instead of a file-location allowlist.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func failf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "check-migration: "+format+"\n", args...)
	os.Exit(1)
}

func main() {
	if _, err := os.Stat("internal/app/runtime_core.go"); err == nil {
		failf("internal/app/runtime_core.go reappeared; keep Runtime split into cohesive services")
	}
	entries, err := os.ReadDir("internal/app")
	if err != nil {
		failf("read internal/app: %v", err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		if strings.HasSuffix(name, "_compat.go") {
			failf("compatibility wrapper %s is forbidden", name)
		}
		path := filepath.Join("internal/app", name)
		info, err := os.Stat(path)
		if err != nil {
			failf("stat %s: %v", path, err)
		}
		_ = info
		data, err := os.ReadFile(path)
		if err != nil {
			failf("read %s: %v", path, err)
		}
		lines := strings.Count(string(data), "\n") + 1
		if lines > 5000 {
			failf("%s has %d lines; split it into cohesive responsibility files", path, lines)
		}
		if name == "runtime.go" && lines > 1600 {
			failf("%s has %d lines; keep Runtime a thin composition/process facade and move adapters to cohesive files", path, lines)
		}
		for _, forbiddenType := range []string{"type contractSessionService ", "type contractModelService "} {
			if strings.Contains(string(data), forbiddenType) {
				failf("%s reintroduced %s; contract services are kernel-owned", path, strings.TrimSpace(forbiddenType))
			}
		}
	}
	// Runner construction is owned by one execution-stack factory.
	err = filepath.WalkDir("internal", func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return walkErr
		}
		if path == "internal/app/agentops/execution_stack.go" {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(data), "agent.NewRunner(") {
			failf("%s constructs agent.NewRunner directly; use ExecutionStackFactory", path)
		}
		return nil
	})
	if err != nil {
		failf("walk internal: %v", err)
	}
	// Tool stack construction must go through ExecutionStackFactory.
	badChatTools := 0
	_ = filepath.WalkDir("internal", func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return walkErr
		}
		if path == "internal/app/agentops/execution_stack.go" || path == "internal/app/agentops/tools.go" {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.Contains(string(data), "agentops.NewChatTools(") {
			badChatTools++
			failf("%s calls agentops.NewChatTools directly; use ExecutionStackFactory", path)
		}
		return nil
	})
	_ = badChatTools
	// Local API test compatibility must not expose an aggregate Runtime interface.
	legacy, err := os.ReadFile("internal/localapi/localapitest/legacy.go")
	if err == nil && strings.Contains(string(legacy), "type Runtime interface") {
		failf("localapitest reintroduced an exported aggregate Runtime interface")
	}
	// Local API must expose focused ports, not an aggregate Runtime interface.
	localapiFiles, err := filepath.Glob("internal/localapi/*.go")
	if err != nil {
		failf("glob localapi: %v", err)
	}
	for _, path := range localapiFiles {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		data, err := os.ReadFile(path)
		if err != nil {
			failf("read %s: %v", path, err)
		}
		if strings.Contains(string(data), "type Runtime interface") {
			failf("%s reintroduced an aggregate Runtime interface", path)
		}
	}
	// Policy V2 enforcement: no nil-policy bypass, no direct tool Execute from
	// the runner or app layer, and exactly one authorization call per invoke.
	prepared, err := os.ReadFile("internal/tool/prepared.go")
	if err != nil {
		failf("read internal/tool/prepared.go: %v", err)
	}
	if strings.Contains(string(prepared), "Policy == nil") || strings.Contains(string(prepared), "authorizer == nil") {
		failf("internal/tool/prepared.go reintroduced a nil-policy bypass")
	}
	if strings.Count(string(prepared), ".Authorize(") != 1 {
		failf("internal/tool/prepared.go must call PolicyEngine.Authorize exactly once per invocation")
	}
	registrySource, err := os.ReadFile("internal/tool/registry.go")
	if err != nil {
		failf("read internal/tool/registry.go: %v", err)
	}
	if !strings.Contains(string(registrySource), "policy.DenyAllAuthorizer()") {
		failf("tool.NewRegistry must substitute the fail-closed DenyAll authorizer for nil Policy")
	}
	if strings.Contains(string(registrySource), "if r.options.Policy == nil") {
		failf("tool.Registry must not skip policy when Policy is nil")
	}
	agentFiles, err := os.ReadDir("internal/agent")
	if err != nil {
		failf("read internal/agent: %v", err)
	}
	var agentSource strings.Builder
	for _, entry := range agentFiles {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		data, readErr := os.ReadFile(filepath.Join("internal/agent", entry.Name()))
		if readErr != nil {
			failf("read internal/agent/%s: %v", entry.Name(), readErr)
		}
		agentSource.Write(data)
	}
	if strings.Contains(agentSource.String(), ".tools.Execute(") || !strings.Contains(agentSource.String(), ".tools.Invoke(") {
		failf("agent runner must invoke tools through Set.Invoke, not direct Execute")
	}
	for _, dir := range []string{"internal/agent", "internal/app"} {
		_ = filepath.WalkDir(dir, func(path string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return walkErr
			}
			data, readErr := os.ReadFile(path)
			if readErr != nil {
				return readErr
			}
			if strings.Contains(string(data), ".tools.Execute(") || strings.Contains(string(data), "Set.Execute(") {
				failf("%s calls concrete tool Execute directly; use tool.Set.Invoke/Registry.Invoke", path)
			}
			return nil
		})
	}
	fmt.Println("check-migration: PASS")
}
