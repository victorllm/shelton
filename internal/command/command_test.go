package command

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func TestParseCommands(t *testing.T) {
	registry := Default()
	tests := []struct {
		name    string
		line    string
		want    Name
		rawArgs string
		args    []string
		wantErr error
	}{
		{name: "not a command", line: "hello", wantErr: ErrNotCommand},
		{name: "plain slash text", line: "not /help", wantErr: ErrNotCommand},
		{name: "empty slash", line: "/", wantErr: &UnknownCommandError{}},
		{name: "exact", line: "/status", want: NameStatus},
		{name: "case insensitive", line: "/StAtUs", want: NameStatus},
		{name: "alias reset", line: "/reset", want: NameNew},
		{name: "alias quit", line: "/quit", want: NameExit},
		{name: "unique prefix", line: "/stat", want: NameStatus},
		{name: "unique alias prefix", line: "/resu", want: NameResume},
		{name: "skills prefix", line: "/ski", want: NameSkills},
		{name: "arguments", line: "/queue   hello  world ", want: NameQueue, rawArgs: "hello  world", args: []string{"hello", "world"}},
		{name: "model argument", line: "/model local/test-model", want: NameModel, rawArgs: "local/test-model", args: []string{"local/test-model"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			invocation, err := registry.Parse(test.line)
			if test.wantErr != nil {
				switch {
				case errors.Is(test.wantErr, ErrNotCommand):
					if !errors.Is(err, ErrNotCommand) {
						t.Fatalf("Parse(%q) error = %v, want ErrNotCommand", test.line, err)
					}
				default:
					var unknown *UnknownCommandError
					if !errors.As(err, &unknown) {
						t.Fatalf("Parse(%q) error = %v, want UnknownCommandError", test.line, err)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("Parse(%q) error = %v", test.line, err)
			}
			if invocation.Name != test.want {
				t.Errorf("Parse(%q) name = %q, want %q", test.line, invocation.Name, test.want)
			}
			if invocation.RawArgs != test.rawArgs {
				t.Errorf("Parse(%q) raw args = %q, want %q", test.line, invocation.RawArgs, test.rawArgs)
			}
			if !reflect.DeepEqual(invocation.Args, test.args) {
				t.Errorf("Parse(%q) args = %#v, want %#v", test.line, invocation.Args, test.args)
			}
		})
	}
}

func TestParseAmbiguousPrefix(t *testing.T) {
	registry := Default()
	tests := []struct {
		line string
		want []Name
	}{
		{line: "/s", want: []Name{NameStop, NameStatus, NameSession, NameSessions, NameSkills}},
		{line: "/st", want: []Name{NameStop, NameStatus}},
		{line: "/m", want: []Name{NameModel, NameMemory}},
		{line: "/r", want: []Name{NameNew, NameResume}},
	}
	for _, test := range tests {
		t.Run(test.line, func(t *testing.T) {
			_, err := registry.Parse(test.line)
			var ambiguous *AmbiguousCommandError
			if !errors.As(err, &ambiguous) {
				t.Fatalf("Parse(%q) error = %v, want AmbiguousCommandError", test.line, err)
			}
			if !reflect.DeepEqual(ambiguous.Candidates, test.want) {
				t.Errorf("candidates = %v, want %v", ambiguous.Candidates, test.want)
			}
			if !strings.Contains(err.Error(), "ambiguous") {
				t.Errorf("error = %q, want ambiguous description", err)
			}
		})
	}
}

func TestParseUnknownCommand(t *testing.T) {
	_, err := Default().Parse("/unknown-command value")
	var unknown *UnknownCommandError
	if !errors.As(err, &unknown) {
		t.Fatalf("Parse() error = %v, want UnknownCommandError", err)
	}
	if unknown.Name != "unknown-command" {
		t.Errorf("unknown name = %q", unknown.Name)
	}
	if _, err := Default().Parse("/"); !errors.As(err, &unknown) {
		t.Fatalf("Parse(/) error = %v, want UnknownCommandError", err)
	}
}

func TestLookupAndSpecs(t *testing.T) {
	registry := Default()
	spec, ok := registry.Lookup("reset")
	if !ok || spec.Name != NameNew {
		t.Fatalf("Lookup(reset) = %+v, %v", spec, ok)
	}
	if _, ok := registry.Lookup("does-not-exist"); ok {
		t.Fatal("Lookup accepted an unknown command")
	}

	specs := registry.Specs()
	seen := make(map[Name]bool, len(specs))
	for _, spec := range specs {
		seen[spec.Name] = true
		if len(spec.Aliases) > 0 {
			spec.Aliases[0] = "mutated"
		}
	}
	for _, name := range []Name{
		NameNew, NameStop, NameStatus, NameModel, NameQueue, NameApprove,
		NameDeny, NameSkills, NameMemory, NameCompact, NameResume, NameHelp,
		NameExit,
	} {
		if !seen[name] {
			t.Errorf("registry is missing /%s", name)
		}
	}
	again, ok := registry.Lookup("reset")
	if !ok || len(again.Aliases) != 1 || again.Aliases[0] != "reset" {
		t.Fatalf("Specs returned a mutable alias slice: %+v", again)
	}
}

func TestRunningPolicies(t *testing.T) {
	registry := Default()
	tests := []struct {
		command string
		want    RunningPolicy
	}{
		{command: "new", want: PolicyInterrupt},
		{command: "reset", want: PolicyInterrupt},
		{command: "stop", want: PolicyBypass},
		{command: "status", want: PolicyBypass},
		{command: "approve", want: PolicyBypass},
		{command: "deny", want: PolicyBypass},
		{command: "model", want: PolicyIdleOnly},
		{command: "compact", want: PolicyIdleOnly},
		{command: "resume", want: PolicyIdleOnly},
		{command: "skills", want: PolicyBypass},
		{command: "memory", want: PolicyBypass},
		{command: "help", want: PolicyBypass},
	}
	for _, test := range tests {
		t.Run(test.command, func(t *testing.T) {
			spec, ok := registry.Lookup(test.command)
			if !ok {
				t.Fatalf("Lookup(%q) failed", test.command)
			}
			if spec.Policy != test.want {
				t.Errorf("policy = %s, want %s", spec.Policy, test.want)
			}
		})
	}
}
