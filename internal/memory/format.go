package memory

import (
	"fmt"
	"strconv"
	"strings"
)

// snapshotRule is the same width as the example in design.md §10.2.
var snapshotRule = strings.Repeat("═", 46)

func formatSnapshot(state State) string {
	var builder strings.Builder
	builder.WriteString(snapshotRule)
	builder.WriteByte('\n')
	builder.WriteString(formatHeader(state))
	builder.WriteByte('\n')
	builder.WriteString(snapshotRule)
	builder.WriteByte('\n')
	builder.WriteString(strings.Join(state.Entries, "\n"+separator+"\n"))
	return builder.String()
}

func formatHeader(state State) string {
	title := string(state.Target)
	if spec, ok := targetSpecs[state.Target]; ok {
		title = spec.title
	}
	return fmt.Sprintf("%s [%d%% — %s/%s chars]",
		title, state.Usage.Percent, formatThousands(state.Usage.Chars), formatThousands(state.Usage.Limit))
}

func formatThousands(value int) string {
	if value < 0 {
		return "-" + formatThousands(-value)
	}
	digits := strconv.Itoa(value)
	if len(digits) <= 3 {
		return digits
	}
	first := len(digits) % 3
	if first == 0 {
		first = 3
	}
	var builder strings.Builder
	builder.Grow(len(digits) + len(digits)/3)
	builder.WriteString(digits[:first])
	for index := first; index < len(digits); index += 3 {
		builder.WriteByte(',')
		builder.WriteString(digits[index : index+3])
	}
	return builder.String()
}
