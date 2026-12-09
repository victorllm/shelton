package acp

import (
	"sort"
	"strings"

	"shelton/internal/command"
)

// CommandInfo is the stable command metadata advertised to ACP clients and
// printed by `shelton acp --print-commands`.
type CommandInfo struct {
	Name          string   `json:"name"`
	Aliases       []string `json:"aliases,omitempty"`
	Usage         string   `json:"usage"`
	Summary       string   `json:"summary"`
	RunningPolicy string   `json:"running_policy"`
}

// AvailableCommands returns the commands the ACP command plane can execute.
// Resume and exit are intentionally omitted: ACP owns session lifecycle and
// the editor closes the agent.
func AvailableCommands() []CommandInfo {
	out := make([]CommandInfo, 0, len(command.Default().Specs()))
	for _, spec := range command.Default().Specs() {
		switch spec.Name {
		case command.NameExit:
			continue
		}
		out = append(out, CommandInfo{
			Name: string(spec.Name), Aliases: append([]string(nil), spec.Aliases...),
			Usage: spec.Usage, Summary: spec.Summary, RunningPolicy: spec.Policy.String(),
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (s *server) sendAvailableCommands(sessionID string) error {
	commands := AvailableCommands()
	out := make([]availableCommand, 0, len(commands))
	for _, item := range commands {
		command := availableCommand{Name: item.Name, Description: item.Summary}
		if hint := strings.TrimSpace(item.Usage); hint != "" {
			command.Input = &availableCommandInput{Hint: hint}
		}
		out = append(out, command)
	}
	return s.sendUpdate(sessionID, availableCommandsUpdate{
		SessionUpdate: updateAvailableCommands, AvailableCommands: out,
	})
}
