// Package command defines the slash-command registry shared by the CLI and
// future gateway frontends.
//
// The registry owns command names, aliases, unique-prefix matching, usage
// text and the policy controlling whether a command may run while a turn is
// active. It performs no I/O and does not execute commands; frontends map the
// parsed invocation to their own handlers. Keeping this package free of agent,
// session and tool dependencies lets every frontend share identical parsing
// semantics without sharing a transport.
package command

import (
	"errors"
	"fmt"
	"sort"
	"strings"
)

// Name is a canonical command name without the leading slash.
type Name string

const (
	NameNew      Name = "new"
	NameStop     Name = "stop"
	NameStatus   Name = "status"
	NameSession  Name = "session"
	NameBudget   Name = "budget"
	NameDoctor   Name = "doctor"
	NameLogs     Name = "logs"
	NameFind     Name = "find"
	NameSessions Name = "sessions"
	NameModel    Name = "model"
	NameQueue    Name = "queue"
	NameApprove  Name = "approve"
	NameDeny     Name = "deny"
	NameSkills   Name = "skills"
	NameMemory   Name = "memory"
	NameCompact  Name = "compact"
	NameResume   Name = "resume"
	NameHelp     Name = "help"
	NameExit     Name = "exit"
)

// RunningPolicy describes how a frontend should treat a command while a turn
// is in flight.
type RunningPolicy int

const (
	// PolicyBypass runs the command immediately without touching the session
	// mailbox. Read-only commands, /stop and approval decisions use it.
	PolicyBypass RunningPolicy = iota
	// PolicyInterrupt cancels the running turn and then runs the command
	// (/new and its alias /reset).
	PolicyInterrupt
	// PolicyIdleOnly rejects the command while a turn is running or messages
	// are queued.
	PolicyIdleOnly
)

// String returns a stable policy label for diagnostics.
func (p RunningPolicy) String() string {
	switch p {
	case PolicyBypass:
		return "bypass"
	case PolicyInterrupt:
		return "interrupt"
	case PolicyIdleOnly:
		return "idle-only"
	default:
		return "unknown"
	}
}

// Spec is one registered command.
type Spec struct {
	Name    Name
	Aliases []string
	Summary string
	Usage   string
	Policy  RunningPolicy
}

// Invocation is one parsed command line.
type Invocation struct {
	Name Name
	Spec Spec
	// Args is the whitespace-split remainder after the command name.
	Args []string
	// RawArgs preserves the remainder before splitting so message arguments
	// keep their original spacing.
	RawArgs string
}

// ErrNotCommand reports that a line is not slash-command shaped. Frontends
// should treat the line as a normal user message.
var ErrNotCommand = errors.New("command: not a slash command")

// UnknownCommandError reports a slash line that matches no command or alias.
// Frontends may fall back to skill commands before showing the error.
type UnknownCommandError struct {
	Name string
}

// Error implements error.
func (e *UnknownCommandError) Error() string {
	return fmt.Sprintf("command: unknown command %q", e.Name)
}

// AmbiguousCommandError reports a prefix that matches more than one command.
type AmbiguousCommandError struct {
	Prefix     string
	Candidates []Name
}

// Error implements error.
func (e *AmbiguousCommandError) Error() string {
	candidates := make([]string, len(e.Candidates))
	for i, name := range e.Candidates {
		candidates[i] = "/" + string(name)
	}
	return fmt.Sprintf("command: %q is ambiguous (matches %s)",
		e.Prefix, strings.Join(candidates, ", "))
}

// Registry is an immutable command registry. It is safe for concurrent use.
type Registry struct {
	specs   []Spec
	exact   map[string]int
	byName  map[Name]int
	aliases map[string]Name
}

// Default returns the process-wide command registry.
func Default() *Registry {
	return defaultRegistry
}

var defaultRegistry = newRegistry([]Spec{
	{
		Name:    NameNew,
		Aliases: []string{"reset"},
		Summary: "Start a new session (cancels a running turn)",
		Usage:   "/new, /reset",
		Policy:  PolicyInterrupt,
	},
	{
		Name:    NameStop,
		Summary: "Cancel the turn that is currently running",
		Usage:   "/stop",
		Policy:  PolicyBypass,
	},
	{
		Name:    NameStatus,
		Summary: "Show session, model, usage, tools and pending approvals",
		Usage:   "/status",
		Policy:  PolicyBypass,
	},
	{
		Name:    NameSession,
		Summary: "Show the current session, workspace, context and queue",
		Usage:   "/session",
		Policy:  PolicyBypass,
	},
	{
		Name:    NameBudget,
		Summary: "Show turn/conversation token and cost budget status",
		Usage:   "/budget",
		Policy:  PolicyBypass,
	},
	{
		Name:    NameDoctor,
		Summary: "Show read-only runtime and profile diagnostics",
		Usage:   "/doctor",
		Policy:  PolicyBypass,
	},
	{
		Name:    NameLogs,
		Summary: "Show the redacted tail of the runtime log",
		Usage:   "/logs [lines]",
		Policy:  PolicyBypass,
	},
	{
		Name:    NameFind,
		Summary: "Search past messages by session without printing transcripts",
		Usage:   "/find <query>",
		Policy:  PolicyBypass,
	},
	{
		Name:    NameSessions,
		Summary: "List recent sessions without printing transcripts",
		Usage:   "/sessions [limit]",
		Policy:  PolicyBypass,
	},
	{
		Name:    NameModel,
		Summary: "Show or switch the model (idle only)",
		Usage:   "/model [name]",
		Policy:  PolicyIdleOnly,
	},
	{
		Name:    NameQueue,
		Summary: "Toggle queue mode or queue a message without interrupting",
		Usage:   "/queue [message]",
		Policy:  PolicyBypass,
	},
	{
		Name:    NameApprove,
		Summary: "Approve a pending dangerous command",
		Usage:   "/approve [id] [once|session|always|confirm]",
		Policy:  PolicyBypass,
	},
	{
		Name:    NameDeny,
		Summary: "Deny a pending dangerous command",
		Usage:   "/deny [id]",
		Policy:  PolicyBypass,
	},
	{
		Name:    NameSkills,
		Summary: "List installed skills; reload the frozen prompt snapshot",
		Usage:   "/skills [reload]",
		Policy:  PolicyBypass,
	},
	{
		Name:    NameMemory,
		Summary: "Show memory and user-profile capacity and entries",
		Usage:   "/memory",
		Policy:  PolicyBypass,
	},
	{
		Name:    NameCompact,
		Summary: "Summarize earlier history into a new session segment",
		Usage:   "/compact",
		Policy:  PolicyIdleOnly,
	},
	{
		Name:    NameResume,
		Summary: "Resume an existing session (idle only)",
		Usage:   "/resume <session-id>",
		Policy:  PolicyIdleOnly,
	},
	{
		Name:    NameHelp,
		Summary: "Show this help",
		Usage:   "/help",
		Policy:  PolicyBypass,
	},
	{
		Name:    NameExit,
		Aliases: []string{"quit"},
		Summary: "Quit",
		Usage:   "/exit",
		Policy:  PolicyBypass,
	},
})

func newRegistry(specs []Spec) *Registry {
	registry := &Registry{
		specs:   append([]Spec(nil), specs...),
		exact:   make(map[string]int, len(specs)),
		byName:  make(map[Name]int, len(specs)),
		aliases: make(map[string]Name),
	}
	for index, spec := range registry.specs {
		registry.specs[index].Aliases = append([]string(nil), spec.Aliases...)
		name := strings.ToLower(string(spec.Name))
		registry.exact[name] = index
		registry.byName[spec.Name] = index
		for _, alias := range spec.Aliases {
			registry.exact[strings.ToLower(alias)] = index
			registry.aliases[strings.ToLower(alias)] = spec.Name
		}
	}
	return registry
}

// Specs returns a copy of the registered commands in help order.
func (r *Registry) Specs() []Spec {
	specs := make([]Spec, len(r.specs))
	copy(specs, r.specs)
	for i := range specs {
		specs[i].Aliases = append([]string(nil), r.specs[i].Aliases...)
	}
	return specs
}

// Lookup resolves an exact canonical name or alias. Prefix matching is only
// performed by Parse.
func (r *Registry) Lookup(name string) (Spec, bool) {
	index, ok := r.exact[strings.ToLower(strings.TrimSpace(name))]
	if !ok {
		return Spec{}, false
	}
	spec := r.specs[index]
	spec.Aliases = append([]string(nil), spec.Aliases...)
	return spec, true
}

// Parse parses one line. Exact canonical names and aliases win over prefix
// matches. A unique prefix of a canonical name or alias is accepted; a prefix
// matching multiple commands returns *AmbiguousCommandError. Lines that are
// not slash-command shaped return ErrNotCommand.
func (r *Registry) Parse(line string) (Invocation, error) {
	line = strings.TrimSpace(line)
	if !strings.HasPrefix(line, "/") {
		return Invocation{}, ErrNotCommand
	}
	rest := strings.TrimSpace(strings.TrimPrefix(line, "/"))
	if rest == "" {
		return Invocation{}, &UnknownCommandError{Name: ""}
	}

	token, rawArgs := splitToken(rest)
	token = strings.ToLower(token)
	if index, ok := r.exact[token]; ok {
		return invocationFor(r.specs[index], rawArgs), nil
	}

	matches := r.prefixMatches(token)
	switch len(matches) {
	case 0:
		return Invocation{}, &UnknownCommandError{Name: token}
	case 1:
		return invocationFor(r.specs[matches[0]], rawArgs), nil
	default:
		candidates := make([]Name, 0, len(matches))
		for _, index := range matches {
			candidates = append(candidates, r.specs[index].Name)
		}
		sort.SliceStable(candidates, func(i, j int) bool {
			return r.byName[candidates[i]] < r.byName[candidates[j]]
		})
		return Invocation{}, &AmbiguousCommandError{Prefix: token, Candidates: candidates}
	}
}

func (r *Registry) prefixMatches(prefix string) []int {
	if prefix == "" {
		return nil
	}
	seen := make(map[int]bool, len(r.specs))
	matches := make([]int, 0, 2)
	add := func(index int) {
		if seen[index] {
			return
		}
		seen[index] = true
		matches = append(matches, index)
	}
	for index, spec := range r.specs {
		if strings.HasPrefix(strings.ToLower(string(spec.Name)), prefix) {
			add(index)
		}
		for _, alias := range spec.Aliases {
			if strings.HasPrefix(strings.ToLower(alias), prefix) {
				add(index)
			}
		}
	}
	sort.Ints(matches)
	return matches
}

func invocationFor(spec Spec, rawArgs string) Invocation {
	rawArgs = strings.TrimSpace(rawArgs)
	invocation := Invocation{
		Name:    spec.Name,
		Spec:    spec,
		RawArgs: rawArgs,
	}
	invocation.Spec.Aliases = append([]string(nil), spec.Aliases...)
	if rawArgs != "" {
		invocation.Args = strings.Fields(rawArgs)
	}
	return invocation
}

func splitToken(value string) (token, rest string) {
	index := strings.IndexAny(value, " \t")
	if index < 0 {
		return value, ""
	}
	return value[:index], strings.TrimSpace(value[index:])
}
