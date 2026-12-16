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
	fmt.Println("check-migration: PASS")
}
