package main

import (
	"fmt"
	"io"
)

var completionCommands = []string{
	"version", "config", "chat", "serve", "attach", "acp", "pairing", "cron",
	"skills", "curator", "checkpoint", "session", "attachments", "audit",
	"approvals", "profile", "paseo", "status", "usage", "doctor", "backup",
	"restore", "completion", "update", "help",
}

func runCompletionCommand(args []string, out, errOut io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(errOut, "usage: shelton completion bash|zsh|fish")
		return 2
	}
	switch args[0] {
	case "bash":
		fmt.Fprintln(out, "# shelton bash completion")
		fmt.Fprintln(out, "_shelton() {")
		fmt.Fprintf(out, "  local cur=\"${COMP_WORDS[COMP_CWORD]}\"\n")
		fmt.Fprintf(out, "  COMPREPLY=( $(compgen -W %q -- \"$cur\") )\n", joinCommands())
		fmt.Fprintln(out, "}")
		fmt.Fprintln(out, "complete -F _shelton shelton")
	case "zsh":
		fmt.Fprintln(out, "#compdef shelton")
		fmt.Fprintf(out, "_arguments '1:command:(%s)' '*::arg:->args'\n", joinCommands())
	case "fish":
		fmt.Fprintln(out, "complete -c shelton -f")
		for _, command := range completionCommands {
			fmt.Fprintf(out, "complete -c shelton -n '__fish_use_subcommand' -a %s\n", command)
		}
	default:
		fmt.Fprintf(errOut, "unknown shell %q; use bash, zsh or fish\n", args[0])
		return 2
	}
	return 0
}

func joinCommands() string {
	out := ""
	for index, command := range completionCommands {
		if index > 0 {
			out += " "
		}
		out += command
	}
	return out
}
