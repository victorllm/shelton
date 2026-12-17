package file_test

import (
	"context"
	"testing"

	"shelton/internal/policy/policytest"
	"shelton/internal/tool"
	"shelton/internal/tool/builtin/file"
)

func TestRegisterFreezesCoreFileTools(t *testing.T) {
	h := newHarness(t, nil)
	definitions := h.set.Definitions()
	names := make([]string, 0, len(definitions))
	for _, definition := range definitions {
		names = append(names, definition.Name)
	}
	want := []string{"patch", "read_file", "search_files", "write_file"}
	if len(names) != len(want) {
		t.Fatalf("definitions = %v, want %v", names, want)
	}
	for index := range want {
		if names[index] != want[index] {
			t.Fatalf("definitions = %v, want %v", names, want)
		}
		if len(definitions[index].Parameters) == 0 {
			t.Fatalf("definition %s has no schema", definitions[index].Name)
		}
	}

	readonly, err := h.registry.Freeze(context.Background(), "readonly")
	if err != nil {
		t.Fatalf("Freeze(readonly): %v", err)
	}
	readonlyNames := make([]string, 0, len(readonly.Definitions()))
	for _, definition := range readonly.Definitions() {
		readonlyNames = append(readonlyNames, definition.Name)
	}
	if len(readonlyNames) != 2 || readonlyNames[0] != "read_file" || readonlyNames[1] != "search_files" {
		t.Fatalf("readonly definitions = %v", readonlyNames)
	}
}

func TestFileToolSchemasRejectInvalidArguments(t *testing.T) {
	h := newHarness(t, nil)
	h.write(t, "file.txt", "data\n")
	cases := []struct {
		name      string
		tool      string
		arguments string
	}{
		{name: "read unknown", tool: "read_file", arguments: `{"path":"file.txt","extra":1}`},
		{name: "write missing", tool: "write_file", arguments: `{"path":"new.txt"}`},
		{name: "patch empty old", tool: "patch", arguments: `{"path":"file.txt","old_string":"","new_string":"x"}`},
		{name: "search zero limit", tool: "search_files", arguments: `{"pattern":"data","max_results":0}`},
		{name: "search bad glob", tool: "search_files", arguments: `{"pattern":"data","glob":"["}`},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			requireCode(t, h.call(t, testCase.tool, testCase.arguments), "INVALID_ARGUMENTS")
		})
	}
}

func TestRegisterRequiresEnvironment(t *testing.T) {
	registry := tool.NewRegistry(tool.Options{Policy: policytest.AllowAll()})
	if err := file.Register(registry, file.Options{}); err == nil {
		t.Fatal("Register without an environment should fail")
	}
}
