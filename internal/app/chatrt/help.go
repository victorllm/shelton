package chatrt

import (
	"fmt"
	"io"

	"shelton/internal/command"
)

func OnOff(value bool) string {
	if value {
		return "on"
	}
	return "off"
}

func WriteHelp(w io.Writer) {
	fmt.Fprintln(w, "Commands:")
	for _, spec := range command.Default().Specs() {
		fmt.Fprintf(w, "  %-46s %s\n", spec.Usage, spec.Summary)
	}
}
