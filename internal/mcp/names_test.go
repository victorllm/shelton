package mcp

import (
	"strings"
	"testing"
)

func TestQualifiedName(t *testing.T) {
	name, err := qualifiedName("demo", "echo")
	if err != nil {
		t.Fatalf("qualifiedName: %v", err)
	}
	if name != "mcp__demo__echo" {
		t.Fatalf("name = %q", name)
	}
	for _, tc := range []struct {
		server string
		tool   string
	}{
		{"demo", ""},
		{"demo", "bad name"},
		{"demo", "bad/tool"},
		{"demo", strings.Repeat("x", 54)},
		{"", "echo"},
	} {
		if _, err := qualifiedName(tc.server, tc.tool); err == nil {
			t.Errorf("qualifiedName(%q, %q) succeeded, want error", tc.server, tc.tool)
		}
	}
}

func TestFilterTools(t *testing.T) {
	tools := []DiscoveredTool{{Name: "a"}, {Name: "b"}, {Name: "c"}}
	cases := []struct {
		name    string
		include []string
		exclude []string
		want    []string
	}{
		{name: "all", want: []string{"a", "b", "c"}},
		{name: "include", include: []string{"a", "c"}, want: []string{"a", "c"}},
		{name: "exclude", exclude: []string{"b"}, want: []string{"a", "c"}},
		{name: "exclude wins", include: []string{"a", "b"}, exclude: []string{"b"}, want: []string{"a"}},
		{name: "no match", include: []string{"z"}, want: nil},
		{name: "whitespace", include: []string{" a "}, want: []string{"a"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			filtered := filterTools(tools, tc.include, tc.exclude)
			got := make([]string, 0, len(filtered))
			for _, item := range filtered {
				got = append(got, item.Name)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("filtered = %v, want %v", got, tc.want)
			}
			for i := range tc.want {
				if got[i] != tc.want[i] {
					t.Fatalf("filtered = %v, want %v", got, tc.want)
				}
			}
		})
	}
}

func TestNewClientRejectsInvalidNames(t *testing.T) {
	lookup := func(string) (string, bool) { return "", false }
	for _, name := range []string{"", "Demo", "bad name", strings.Repeat("a", 25)} {
		if _, err := NewClient(ClientOptions{Name: name, Command: "server", LookupEnv: lookup}); err == nil {
			t.Errorf("NewClient accepted name %q", name)
		}
	}
}
