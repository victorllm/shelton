package approval

import "strings"

// shellWord is one dequoted word from a shell command. The parser is not a
// complete POSIX shell implementation; it only needs command boundaries,
// command names, arguments, redirections and quoting well enough to avoid
// obvious false positives while still catching nested command strings.
type shellWord struct {
	text   string
	quoted bool
}

type shellRedirect struct {
	op     string
	target string
}

type shellCommand struct {
	words []shellWord
	// redirects contains output and input targets. Only output redirects are
	// considered for protected-path checks.
	redirects []shellRedirect
	// separator is the control operator that preceded this command: "", ";",
	// "&&", "||", "|", "&", "(" or ")".
	separator string
	// background is true when the command was terminated by a single "&".
	background bool
	// processSubstitution is true when "<(" or ">(" appeared in this command.
	processSubstitution bool
}

type shellParser struct {
	input string
	pos   int

	commands  []shellCommand
	words     []shellWord
	redirects []shellRedirect
	word      strings.Builder

	wordStarted bool
	wordQuoted  bool

	separator           string
	pendingRedirect     string
	processSubstitution bool
}

func parseShell(input string) []shellCommand {
	parser := &shellParser{input: input}
	parser.parse()
	return parser.commands
}

func (p *shellParser) parse() {
	for p.pos < len(p.input) {
		switch current := p.input[p.pos]; current {
		case ' ', '\t', '\r':
			p.flushWord()
			p.pos++
		case '\n':
			p.flushWord()
			p.finishCommand(";")
			p.separator = ";"
			p.pos++
		case '\'':
			p.readSingleQuoted()
		case '"':
			p.readDoubleQuoted()
		case '\\':
			p.pos++
			if p.pos >= len(p.input) {
				continue
			}
			if p.input[p.pos] == '\n' {
				p.pos++
				continue
			}
			p.word.WriteByte(p.input[p.pos])
			p.wordStarted = true
			p.pos++
		case '#':
			if p.wordStarted || p.pendingRedirect != "" {
				p.word.WriteByte(current)
				p.wordStarted = true
				p.pos++
				continue
			}
			for p.pos < len(p.input) && p.input[p.pos] != '\n' {
				p.pos++
			}
		case '>', '<':
			p.readRedirect()
		case '&':
			if p.pos+1 < len(p.input) && p.input[p.pos+1] == '>' {
				p.flushWord()
				p.pendingRedirect = "&>"
				p.pos += 2
				continue
			}
			p.flushWord()
			if p.pos+1 < len(p.input) && p.input[p.pos+1] == '&' {
				p.finishCommand("&&")
				p.separator = "&&"
				p.pos += 2
				continue
			}
			p.finishCommand("&")
			p.separator = "&"
			p.pos++
		case '|':
			p.flushWord()
			operator := "|"
			if p.pos+1 < len(p.input) && p.input[p.pos+1] == '|' {
				operator = "||"
				p.pos++
			}
			p.finishCommand(operator)
			p.separator = operator
			p.pos++
		case ';':
			p.flushWord()
			p.finishCommand(";")
			p.separator = ";"
			p.pos++
		case '(', ')':
			p.flushWord()
			operator := string(current)
			p.finishCommand(operator)
			p.separator = operator
			p.pos++
		default:
			p.word.WriteByte(current)
			p.wordStarted = true
			p.pos++
		}
	}
	p.flushWord()
	p.finishCommand("")
}

func (p *shellParser) readSingleQuoted() {
	p.wordStarted = true
	p.wordQuoted = true
	p.pos++
	for p.pos < len(p.input) {
		current := p.input[p.pos]
		p.pos++
		if current == '\'' {
			return
		}
		p.word.WriteByte(current)
	}
}

func (p *shellParser) readDoubleQuoted() {
	p.wordStarted = true
	p.wordQuoted = true
	p.pos++
	for p.pos < len(p.input) {
		current := p.input[p.pos]
		switch current {
		case '"':
			p.pos++
			return
		case '\\':
			p.pos++
			if p.pos >= len(p.input) {
				return
			}
			escaped := p.input[p.pos]
			switch escaped {
			case '"', '\\', '$', '`':
				p.word.WriteByte(escaped)
			default:
				p.word.WriteByte('\\')
				p.word.WriteByte(escaped)
			}
			p.pos++
		default:
			p.word.WriteByte(current)
			p.pos++
		}
	}
}

func (p *shellParser) readRedirect() {
	p.flushWord()
	current := p.input[p.pos]
	operator := string(current)
	p.pos++

	switch current {
	case '>':
		if p.pos < len(p.input) {
			switch p.input[p.pos] {
			case '>':
				operator = ">>"
				p.pos++
			case '|':
				operator = ">|"
				p.pos++
			case '&':
				// >&1 and >&- duplicate or close a descriptor; they have no
				// filename target.
				p.pos++
				for p.pos < len(p.input) && (isDigit(p.input[p.pos]) || p.input[p.pos] == '-') {
					p.pos++
				}
				return
			}
		}
	case '<':
		if p.pos < len(p.input) {
			switch p.input[p.pos] {
			case '<':
				operator = "<<"
				p.pos++
				if p.pos < len(p.input) && p.input[p.pos] == '<' {
					operator = "<<<"
					p.pos++
				}
			case '&':
				p.pos++
				for p.pos < len(p.input) && (isDigit(p.input[p.pos]) || p.input[p.pos] == '-') {
					p.pos++
				}
				return
			}
		}
	}

	if p.pos < len(p.input) && p.input[p.pos] == '(' && (operator == ">" || operator == "<") {
		p.processSubstitution = true
		return
	}
	// "&>" has no numeric descriptor and always takes a target.
	p.pendingRedirect = operator
}

func (p *shellParser) flushWord() {
	if !p.wordStarted {
		return
	}
	word := shellWord{text: p.word.String(), quoted: p.wordQuoted}
	p.word.Reset()
	p.wordStarted = false
	p.wordQuoted = false
	if p.pendingRedirect != "" {
		p.redirects = append(p.redirects, shellRedirect{op: p.pendingRedirect, target: word.text})
		p.pendingRedirect = ""
		return
	}
	p.words = append(p.words, word)
}

func (p *shellParser) finishCommand(terminator string) {
	if len(p.words) == 0 && len(p.redirects) == 0 {
		p.words = nil
		p.redirects = nil
		p.processSubstitution = false
		return
	}
	p.commands = append(p.commands, shellCommand{
		words:               p.words,
		redirects:           p.redirects,
		separator:           p.separator,
		background:          terminator == "&",
		processSubstitution: p.processSubstitution,
	})
	p.words = nil
	p.redirects = nil
	p.processSubstitution = false
}

func isDigit(value byte) bool { return value >= '0' && value <= '9' }
