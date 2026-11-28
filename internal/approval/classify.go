package approval

import (
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const maxNestedDepth = 3

var (
	forkBombRE = regexp.MustCompile(`:\s*\(\s*\)\s*\{\s*:\s*\|\s*:\s*&\s*\}\s*;\s*:`)

	sqlDropRE   = regexp.MustCompile(`(?i)\b(?:drop\s+(?:table|database|schema|index|view|function|trigger)|truncate\s+(?:table\s+)?[a-z0-9_"'.\x60]+)`)
	sqlDeleteRE = regexp.MustCompile(`(?is)\bdelete\s+from\b([^;]*)(?:;|$)`)
	sqlWhereRE  = regexp.MustCompile(`(?i)\bwhere\b`)
)

var reasonDescriptions = map[ReasonCode]string{
	ReasonRootDelete:        "recursive deletion of a filesystem root",
	ReasonNoPreserveRoot:    "rm --no-preserve-root targets the filesystem root",
	ReasonForkBomb:          "fork bomb pattern",
	ReasonFilesystemFormat:  "filesystem creation on a block device",
	ReasonBlockDeviceWrite:  "raw write to a block device",
	ReasonRecursiveDelete:   "recursive file deletion",
	ReasonRootPathDelete:    "deletion targeting a filesystem root",
	ReasonPermissionChange:  "chmod or chown permission change",
	ReasonDiskOperation:     "raw disk or filesystem operation",
	ReasonDestructiveSQL:    "destructive SQL statement",
	ReasonSensitivePath:     "access to a protected or secret path",
	ReasonSensitiveWorkdir:  "command runs inside a protected directory",
	ReasonServiceControl:    "system service or power control",
	ReasonKillAll:           "killing processes by name or killing all processes",
	ReasonInterpreter:       "inline interpreter execution",
	ReasonPipeToShell:       "downloaded content piped to an interpreter",
	ReasonProcessSubstitute: "process substitution",
	ReasonIndirectDelete:    "indirect recursive deletion",
	ReasonInPlaceEdit:       "in-place file editing",
	ReasonPrivilege:         "privilege escalation",
	ReasonSelfTermination:   "stopping Shelton or its gateway",
	ReasonBackgroundGateway: "background gateway outside a service manager",
}

var commandWrappers = map[string]bool{
	"sudo": true, "doas": true, "pkexec": true,
	"command": true, "builtin": true, "exec": true, "nohup": true,
	"setsid": true, "time": true, "nice": true, "ionice": true,
	"stdbuf": true, "env": true, "timeout": true, "chroot": true,
	// BusyBox and Toybox take the real command as their first positional
	// argument, so "busybox rm -rf /" must resolve to rm.
	"busybox": true, "toybox": true,
}

var privilegedWrappers = map[string]bool{
	"sudo": true, "doas": true, "pkexec": true,
}

var sensitivePathParts = []string{
	"/.ssh", "/.shelton", "/.aws", "/.gnupg",
	"$shelton_home", "${shelton_home}",
}

var sensitiveFileNames = map[string]bool{
	".env": true, ".netrc": true, ".git-credentials": true,
	"id_rsa": true, "id_dsa": true, "id_ecdsa": true, "id_ed25519": true,
}

var sensitiveSystemPaths = []string{
	"/etc/shadow", "/etc/gshadow", "/etc/sudoers", "/etc/ssh",
	"/etc/ssl/private", "/etc/pki/private",
}

var etcWriteCommands = map[string]bool{
	"tee": true, "touch": true, "truncate": true, "rm": true, "cp": true,
	"mv": true, "install": true, "ln": true, "rsync": true, "chmod": true,
	"chown": true, "chgrp": true, "shred": true, "dd": true, "patch": true,
}

var diskCommands = map[string]bool{
	"dd": true, "fdisk": true, "sfdisk": true, "parted": true, "gdisk": true,
	"wipefs": true, "shred": true,
}

var databaseClients = map[string]bool{
	"psql": true, "mysql": true, "mariadb": true, "sqlite3": true,
	"sqlcmd": true, "clickhouse-client": true, "cockroach": true,
}

var interpreterCommands = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true,
	"fish": true, "ash": true, "python": true, "python2": true, "python3": true,
	"node": true, "nodejs": true, "ruby": true, "perl": true, "php": true,
	"lua": true, "luajit": true, "osascript": true, "eval": true,
}

var shellCommands = map[string]bool{
	"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true,
	"fish": true, "ash": true,
}

var downloaderCommands = map[string]bool{"curl": true, "wget": true}

var serviceVerbs = map[string]bool{
	"stop": true, "restart": true, "reload": true, "try-restart": true,
	"force-reload": true, "condrestart": true, "disable": true, "mask": true,
	"kill": true, "reboot": true, "poweroff": true, "halt": true, "kexec": true,
}

var powerCommands = map[string]bool{
	"reboot": true, "shutdown": true, "halt": true, "poweroff": true,
}

// Assess classifies one command without a working directory.
func Assess(command string) Assessment { return AssessInDir(command, "") }

// AssessInDir classifies one command. cwd, when absolute, resolves relative
// delete targets and identifies protected working directories.
func AssessInDir(command, cwd string) Assessment {
	return assess(command, strings.TrimSpace(cwd), 0)
}

func assess(command, cwd string, depth int) Assessment {
	command = strings.TrimSpace(command)
	if command == "" {
		return Assessment{Risk: RiskSafe}
	}
	commands := parseShell(command)
	hard := hardReasons(command, commands, cwd, depth)
	if len(hard) > 0 {
		return Assessment{Risk: RiskBlocked, Reasons: normalizeReasons(hard)}
	}
	danger := dangerReasons(command, commands, cwd)
	if len(danger) > 0 {
		return Assessment{Risk: RiskDangerous, Reasons: normalizeReasons(danger)}
	}
	return Assessment{Risk: RiskSafe}
}

func hardReasons(raw string, commands []shellCommand, cwd string, depth int) []Reason {
	var reasons []Reason
	add := func(code ReasonCode) { reasons = append(reasons, reasonFor(code)) }

	for _, command := range commands {
		name, args, _ := resolveCommand(command.words)
		switch {
		case name == "rm":
			recursive, force, noPreserveRoot, targets := rmFlags(args)
			if noPreserveRoot {
				add(ReasonNoPreserveRoot)
			}
			for _, target := range targets {
				if !rootTarget(target, cwd) {
					continue
				}
				if recursive || force || rootGlobTarget(target, cwd) {
					add(ReasonRootDelete)
				}
			}
		case isMkfs(name):
			for _, arg := range args {
				if isBlockDevice(arg) {
					add(ReasonFilesystemFormat)
					break
				}
			}
		case name == "dd":
			for _, output := range ddOutputs(args) {
				if isBlockDevice(output) {
					add(ReasonBlockDeviceWrite)
					break
				}
			}
		}

		for _, redirect := range command.redirects {
			if !outputRedirect(redirect.op) {
				continue
			}
			if isBlockDevice(redirect.target) {
				add(ReasonBlockDeviceWrite)
			}
		}

		if depth < maxNestedDepth {
			if script, ok := inlineScript(name, args); ok {
				inner := assess(script, cwd, depth+1)
				if inner.Blocked() {
					reasons = append(reasons, inner.Reasons...)
				}
			}
		}
	}

	if forkBombRE.MatchString(unquotedText(raw)) {
		add(ReasonForkBomb)
	}
	return reasons
}

type resolvedCommand struct {
	name     string
	args     []string
	wrappers []string
}

func dangerReasons(raw string, commands []shellCommand, cwd string) []Reason {
	var reasons []Reason
	add := func(code ReasonCode) { reasons = append(reasons, reasonFor(code)) }

	resolved := make([]resolvedCommand, len(commands))
	for index, command := range commands {
		name, args, wrappers := resolveCommand(command.words)
		resolved[index] = resolvedCommand{name: name, args: args, wrappers: wrappers}
	}

	if len(commands) > 0 && sensitiveWorkdir(cwd) {
		add(ReasonSensitiveWorkdir)
	}

	for index, command := range commands {
		current := resolved[index]
		name, args := current.name, current.args

		for _, wrapper := range current.wrappers {
			if privilegedWrappers[wrapper] {
				add(ReasonPrivilege)
				break
			}
		}
		if name == "su" || name == "doas" || name == "pkexec" {
			add(ReasonPrivilege)
		}

		switch name {
		case "rm":
			recursive, _, _, targets := rmFlags(args)
			if recursive {
				add(ReasonRecursiveDelete)
			}
			for _, target := range targets {
				if rootTarget(target, cwd) {
					add(ReasonRootPathDelete)
				}
			}
		case "chmod", "chown", "chgrp":
			add(ReasonPermissionChange)
		}

		if isMkfs(name) || diskCommands[name] {
			add(ReasonDiskOperation)
		}
		if name == "find" && findIndirectDelete(args) {
			add(ReasonIndirectDelete)
		}
		if name == "xargs" && xargsIndirectDelete(args) {
			add(ReasonIndirectDelete)
		}
		if (name == "sed" || name == "perl" || name == "ruby") && hasInPlace(args) {
			add(ReasonInPlaceEdit)
		}
		if _, ok := inlineScript(name, args); ok {
			add(ReasonInterpreter)
		}
		if serviceControl(name, args) {
			add(ReasonServiceControl)
		}
		if killAll(name, args) {
			add(ReasonKillAll)
		}
		if selfTermination(name, args) {
			add(ReasonSelfTermination)
		}
		if backgroundGateway(current, command.background) {
			add(ReasonBackgroundGateway)
		}
		if sensitivePaths(command, name, args) {
			add(ReasonSensitivePath)
		}
		if databaseClients[name] && destructiveSQL(args) {
			add(ReasonDestructiveSQL)
		}
		if command.processSubstitution {
			add(ReasonProcessSubstitute)
		}
	}

	if pipelineToInterpreter(commands, resolved) {
		add(ReasonPipeToShell)
	}
	return reasons
}

func reasonFor(code ReasonCode) Reason {
	return Reason{Code: code, Description: reasonDescriptions[code]}
}

func normalizeReasons(reasons []Reason) []Reason {
	if len(reasons) == 0 {
		return nil
	}
	seen := make(map[ReasonCode]bool, len(reasons))
	normalized := make([]Reason, 0, len(reasons))
	for _, reason := range reasons {
		if reason.Code == "" || seen[reason.Code] {
			continue
		}
		seen[reason.Code] = true
		normalized = append(normalized, reason)
	}
	sort.Slice(normalized, func(i, j int) bool { return normalized[i].Code < normalized[j].Code })
	return normalized
}

func resolveCommand(words []shellWord) (string, []string, []string) {
	args := make([]string, len(words))
	for index, word := range words {
		args[index] = word.text
	}

	index := 0
	var wrappers []string
	for index < len(args) {
		if isAssignment(args[index]) {
			index++
			continue
		}
		name := commandBase(args[index])
		if !commandWrappers[name] {
			return name, args[index+1:], wrappers
		}
		wrappers = append(wrappers, name)
		index++
		index = skipWrapperArguments(name, args, index)
	}
	return "", nil, wrappers
}

func skipWrapperArguments(name string, args []string, index int) int {
	for index < len(args) {
		arg := args[index]
		if arg == "--" {
			return index + 1
		}
		if name == "timeout" {
			if strings.HasPrefix(arg, "-") {
				if optionConsumesValue(name, arg) {
					index += 2
				} else {
					index++
				}
				continue
			}
			// The first positional value is the duration; the command follows.
			return index + 1
		}
		if name == "chroot" {
			if strings.HasPrefix(arg, "-") {
				index++
				continue
			}
			// The first positional value is the new root; the command follows.
			return index + 1
		}
		if strings.HasPrefix(arg, "-") {
			if optionConsumesValue(name, arg) {
				index += 2
			} else {
				index++
			}
			continue
		}
		if isAssignment(arg) && (name == "env" || name == "exec") {
			index++
			continue
		}
		return index
	}
	return index
}

func optionConsumesValue(name, arg string) bool {
	if strings.Contains(arg, "=") {
		return false
	}
	switch name {
	case "sudo":
		return matchesAny(arg, "-u", "--user", "-g", "--group", "-p", "--prompt",
			"-C", "--close-from", "-h", "--host", "-r", "--role", "-t", "--type",
			"-U", "--other-user", "-D", "--chdir", "-R", "--chroot", "-T", "--command-timeout")
	case "doas":
		return matchesAny(arg, "-u", "-C")
	case "pkexec":
		return matchesAny(arg, "--user")
	case "env":
		return matchesAny(arg, "-u", "--unset", "-S", "--split-string", "-C", "--chdir")
	case "nice":
		return matchesAny(arg, "-n", "--adjustment")
	case "ionice":
		return matchesAny(arg, "-c", "--class", "-n", "--classdata", "-p", "--pid", "-P", "--pgid", "-u", "--uid")
	case "exec":
		return matchesAny(arg, "-a")
	case "time":
		return matchesAny(arg, "-f", "--format", "-o", "--output")
	case "timeout":
		return matchesAny(arg, "-s", "--signal", "-k", "--kill-after")
	default:
		return false
	}
}

func matchesAny(value string, candidates ...string) bool {
	for _, candidate := range candidates {
		if value == candidate {
			return true
		}
	}
	return false
}

func commandBase(value string) string {
	value = strings.ReplaceAll(strings.TrimSpace(value), "\\", "/")
	return strings.ToLower(path.Base(value))
}

func isAssignment(value string) bool {
	index := strings.IndexByte(value, '=')
	if index <= 0 {
		return false
	}
	for position, char := range value[:index] {
		switch {
		case char == '_':
		case char >= 'a' && char <= 'z':
		case char >= 'A' && char <= 'Z':
		case position > 0 && char >= '0' && char <= '9':
		default:
			return false
		}
	}
	return true
}

func isMkfs(name string) bool {
	return name == "mkfs" || strings.HasPrefix(name, "mkfs.")
}

func rmFlags(args []string) (recursive, force, noPreserveRoot bool, targets []string) {
	endOfFlags := false
	for _, arg := range args {
		if !endOfFlags && arg == "--" {
			endOfFlags = true
			continue
		}
		if !endOfFlags && strings.HasPrefix(arg, "--") {
			switch arg {
			case "--recursive":
				recursive = true
			case "--force":
				force = true
			case "--no-preserve-root":
				noPreserveRoot = true
			}
			continue
		}
		if !endOfFlags && len(arg) > 1 && arg[0] == '-' {
			for _, flag := range arg[1:] {
				switch flag {
				case 'r', 'R':
					recursive = true
				case 'f':
					force = true
				}
			}
			continue
		}
		targets = append(targets, arg)
	}
	return recursive, force, noPreserveRoot, targets
}

func resolveTarget(target, cwd string) string {
	target = strings.TrimSpace(target)
	if target == "" || strings.ContainsAny(target, "$`") || strings.HasPrefix(target, "~") {
		return ""
	}
	if !path.IsAbs(target) {
		if cwd == "" || !path.IsAbs(cwd) {
			return ""
		}
		target = path.Join(cwd, target)
	}
	return path.Clean(target)
}

func rootTarget(target, cwd string) bool {
	resolved := resolveTarget(target, cwd)
	if resolved == "" {
		return false
	}
	if resolved == "/" {
		return true
	}
	rest := strings.TrimPrefix(resolved, "/")
	if rest == resolved || rest == "" {
		return false
	}
	return strings.Trim(rest, "*/.") == ""
}

func rootGlobTarget(target, cwd string) bool {
	resolved := resolveTarget(target, cwd)
	if resolved == "" {
		return false
	}
	rest := strings.TrimPrefix(path.Clean(resolved), "/")
	if rest == "" || !strings.Contains(rest, "*") {
		return false
	}
	return strings.Trim(rest, "*/.") == ""
}

func ddOutputs(args []string) []string {
	var outputs []string
	for index, arg := range args {
		if len(arg) > 3 && strings.EqualFold(arg[:3], "of=") {
			outputs = append(outputs, arg[3:])
			continue
		}
		if arg == "of" && index+1 < len(args) {
			outputs = append(outputs, args[index+1])
		}
	}
	return outputs
}

func isBlockDevice(value string) bool {
	cleaned := path.Clean(strings.TrimSpace(value))
	if !strings.HasPrefix(cleaned, "/dev/") {
		return false
	}
	name := strings.TrimPrefix(cleaned, "/dev/")
	for _, prefix := range []string{
		"sd", "hd", "vd", "xvd", "nvme", "mmcblk", "disk/", "mapper/",
		"dm-", "md", "loop", "ram", "root",
	} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func outputRedirect(operator string) bool {
	return !strings.HasPrefix(operator, "<")
}

func inlineScript(name string, args []string) (string, bool) {
	switch name {
	case "sh", "bash", "zsh", "dash", "ksh", "fish", "ash", "su":
		return shortFlagScript(args, 'c')
	case "python", "python2", "python3":
		return exactFlagScript(args, "-c")
	case "perl", "ruby", "node", "nodejs", "lua", "luajit":
		return exactFlagScript(args, "-e", "--eval")
	case "php":
		return exactFlagScript(args, "-r")
	case "osascript":
		return exactFlagScript(args, "-e")
	case "eval":
		if len(args) == 0 {
			return "", false
		}
		return strings.Join(args, " "), true
	default:
		return "", false
	}
}

func shortFlagScript(args []string, flag rune) (string, bool) {
	for index, arg := range args {
		if arg == "--" {
			return "", false
		}
		if !strings.HasPrefix(arg, "-") || strings.HasPrefix(arg, "--") {
			continue
		}
		if !strings.ContainsRune(arg[1:], flag) {
			continue
		}
		if index+1 < len(args) {
			return args[index+1], true
		}
		return "", false
	}
	return "", false
}

func exactFlagScript(args []string, flags ...string) (string, bool) {
	for index, arg := range args {
		for _, flag := range flags {
			if arg == flag && index+1 < len(args) {
				return args[index+1], true
			}
		}
	}
	return "", false
}

func findIndirectDelete(args []string) bool {
	deleteCommands := map[string]bool{
		"rm": true, "shred": true, "unlink": true, "rmdir": true,
		"sh": true, "bash": true, "zsh": true,
	}
	for index, arg := range args {
		if arg == "-delete" {
			return true
		}
		switch arg {
		case "-exec", "-execdir", "-ok", "-okdir":
			if index+1 < len(args) && deleteCommands[commandBase(args[index+1])] {
				return true
			}
		}
	}
	return false
}

func xargsIndirectDelete(args []string) bool {
	deleteCommands := map[string]bool{
		"rm": true, "shred": true, "unlink": true, "rmdir": true,
		"sh": true, "bash": true, "zsh": true,
	}
	for _, arg := range args {
		if deleteCommands[commandBase(arg)] {
			return true
		}
	}
	return false
}

func hasInPlace(args []string) bool {
	endOfFlags := false
	for _, arg := range args {
		if !endOfFlags && arg == "--" {
			endOfFlags = true
			continue
		}
		if endOfFlags || !strings.HasPrefix(arg, "-") {
			continue
		}
		if arg == "--in-place" || strings.HasPrefix(arg, "--in-place=") {
			return true
		}
		if !strings.HasPrefix(arg, "--") && len(arg) > 1 {
			for _, flag := range arg[1:] {
				if flag == 'i' {
					return true
				}
			}
		}
	}
	return false
}

func serviceControl(name string, args []string) bool {
	if powerCommands[name] {
		return true
	}
	positionals := make([]string, 0, 3)
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
			continue
		}
		positionals = append(positionals, arg)
	}
	switch name {
	case "systemctl":
		return len(positionals) > 0 && serviceVerbs[positionals[0]]
	case "service", "rc-service":
		return len(positionals) > 1 && serviceVerbs[positionals[1]]
	case "launchctl":
		return len(positionals) > 0 && matchesAny(positionals[0], "unload", "remove", "bootout")
	case "init":
		return len(positionals) > 0 && matchesAny(positionals[0], "0", "6")
	default:
		return false
	}
}

func killAll(name string, args []string) bool {
	switch name {
	case "pkill", "killall", "killall5":
		return true
	case "kill":
		for _, arg := range args {
			if arg == "-1" || arg == "0" || arg == "1" {
				return true
			}
		}
	}
	return false
}

func selfTermination(name string, args []string) bool {
	targetsShelton := false
	for _, arg := range args {
		lower := strings.ToLower(arg)
		if strings.Contains(lower, "shelton") || strings.Contains(lower, "gateway") {
			targetsShelton = true
			break
		}
	}
	if !targetsShelton {
		return false
	}
	switch name {
	case "kill", "pkill", "killall", "killall5":
		return true
	case "systemctl", "service", "rc-service", "launchctl":
		// Status and inspection commands are harmless; only destructive
		// service actions on Shelton or its gateway are flagged.
		return serviceControl(name, args)
	default:
		return false
	}
}

func backgroundGateway(command resolvedCommand, background bool) bool {
	if command.name == "shelton" {
		subcommand := false
		for _, arg := range command.args {
			if arg == "serve" || arg == "gateway" {
				subcommand = true
				break
			}
		}
		if !subcommand {
			return false
		}
		if background {
			return true
		}
		for _, wrapper := range command.wrappers {
			if wrapper == "nohup" || wrapper == "setsid" {
				return true
			}
		}
		return false
	}
	if command.name == "tmux" || command.name == "screen" {
		joined := strings.ToLower(strings.Join(command.args, " "))
		return strings.Contains(joined, "shelton") &&
			(strings.Contains(joined, "serve") || strings.Contains(joined, "gateway"))
	}
	return false
}

func pipelineToInterpreter(commands []shellCommand, resolved []resolvedCommand) bool {
	var pipeline []resolvedCommand
	for index, current := range resolved {
		if index == 0 || commands[index].separator != "|" {
			pipeline = pipeline[:0]
		}
		if isInterpreter(current.name) && pipelineHasDownloader(pipeline) {
			return true
		}
		pipeline = append(pipeline, current)
	}
	return false
}

func pipelineHasDownloader(pipeline []resolvedCommand) bool {
	for _, command := range pipeline {
		if downloaderCommands[command.name] {
			return true
		}
	}
	return false
}

func isInterpreter(name string) bool {
	return shellCommands[name] || interpreterCommands[name]
}

func sensitivePaths(command shellCommand, name string, args []string) bool {
	for _, arg := range args {
		if alwaysSensitivePath(arg) {
			return true
		}
	}
	for _, redirect := range command.redirects {
		if alwaysSensitivePath(redirect.target) {
			return true
		}
	}
	if writesUnderEtc(name, args, command.redirects) {
		return true
	}
	return false
}

func alwaysSensitivePath(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" {
		return false
	}
	lower := strings.ToLower(value)
	for _, part := range sensitivePathParts {
		if strings.Contains(lower, part) {
			return true
		}
	}
	if hasSensitiveFileName(value) {
		return true
	}
	for _, sensitive := range sensitiveSystemPaths {
		if lower == sensitive || strings.HasPrefix(lower, sensitive+"/") {
			return true
		}
	}
	return false
}

func hasSensitiveFileName(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" {
		return false
	}
	if index := strings.IndexByte(value, '='); index >= 0 {
		if isSensitiveBaseName(value[index+1:]) {
			return true
		}
	}
	if isSensitiveBaseName(value) {
		return true
	}
	// A sensitive file name inside a path is suspicious. Message arguments such
	// as `git commit -m "update .env"` must not match just because they mention
	// a file, so bare words with spaces are ignored.
	if strings.ContainsAny(value, "/\\") && !strings.ContainsAny(value, " \t") {
		fields := strings.FieldsFunc(value, func(r rune) bool {
			return r == '/' || r == '\\'
		})
		for _, field := range fields {
			if isSensitiveBaseName(field) {
				return true
			}
		}
	}
	return false
}

func isSensitiveBaseName(value string) bool {
	value = strings.Trim(value, `"'`)
	if value == "" || strings.ContainsAny(value, " \t/\\") {
		return false
	}
	lower := strings.ToLower(value)
	return sensitiveFileNames[lower] || strings.HasPrefix(lower, ".env.")
}

func writesUnderEtc(name string, args []string, redirects []shellRedirect) bool {
	for _, redirect := range redirects {
		if outputRedirect(redirect.op) && isEtcPath(redirect.target) {
			return true
		}
	}
	if name == "sed" {
		if !hasInPlace(args) {
			return false
		}
	} else if !etcWriteCommands[name] {
		return false
	}
	for _, arg := range args {
		if isEtcPath(arg) {
			return true
		}
	}
	return false
}

func isEtcPath(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" {
		return false
	}
	if index := strings.IndexByte(value, '='); index >= 0 {
		value = value[index+1:]
	}
	value = strings.Trim(value, `"'`)
	return value == "/etc" || strings.HasPrefix(value, "/etc/") || strings.Contains(value, "/etc/")
}

func sensitiveWorkdir(cwd string) bool {
	if cwd == "" || !filepath.IsAbs(cwd) {
		return false
	}
	cleaned := strings.ToLower(filepath.ToSlash(filepath.Clean(cwd)))
	if cleaned == "/etc" || strings.HasPrefix(cleaned, "/etc/") {
		return true
	}
	for _, part := range []string{"/.ssh", "/.shelton", "/.aws", "/.gnupg"} {
		if strings.Contains(cleaned, part) {
			return true
		}
	}
	return false
}

func destructiveSQL(args []string) bool {
	statement := strings.Join(args, " ")
	if sqlDropRE.MatchString(statement) {
		return true
	}
	for _, match := range sqlDeleteRE.FindAllStringSubmatch(statement, -1) {
		if len(match) < 2 {
			continue
		}
		if !sqlWhereRE.MatchString(match[1]) {
			return true
		}
	}
	return false
}

// unquotedText masks single-quoted, double-quoted, escaped and commented text
// so raw patterns such as a fork bomb do not match inside a harmless echo.
func unquotedText(input string) string {
	var builder strings.Builder
	state := byte(0)
	for index := 0; index < len(input); index++ {
		current := input[index]
		switch state {
		case 0:
			switch current {
			case '\'':
				state = '\''
				builder.WriteByte(' ')
			case '"':
				state = '"'
				builder.WriteByte(' ')
			case '\\':
				index++
				builder.WriteByte(' ')
			case '#':
				if index == 0 || strings.ContainsRune(" \t\n;|&(", rune(input[index-1])) {
					for index < len(input) && input[index] != '\n' {
						index++
					}
					if index < len(input) {
						builder.WriteByte('\n')
					}
				} else {
					builder.WriteByte(current)
				}
			default:
				builder.WriteByte(current)
			}
		case '\'':
			builder.WriteByte(' ')
			if current == '\'' {
				state = 0
			}
		case '"':
			builder.WriteByte(' ')
			if current == '\\' && index+1 < len(input) {
				index++
				builder.WriteByte(' ')
			} else if current == '"' {
				state = 0
			}
		}
	}
	return builder.String()
}
