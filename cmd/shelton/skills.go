package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"shelton/internal/app/agentops"
	"strings"
	"text/tabwriter"

	skillstore "shelton/internal/skill"
	"shelton/internal/skill/hub"
)

const skillsUsage = `Usage:
  shelton skills list [flags]
  shelton skills install [flags] <source>
  shelton skills lock [flags]
  shelton skills verify [flags]
  shelton skills bundle list [flags]
  shelton skills bundle show [flags] <bundle>
  shelton skills bundle create [flags] <name>
  shelton skills bundle delete <name>

Manage profile skills and skill bundles offline. Hub imports are staged in
skills/.hub/quarantine, scanned, hashed, recorded in skills/.hub/lock.json and
audited in skills/.hub/audit.log. Mutating commands take the exclusive profile
lock, so stop "shelton serve" first; read-only list/verify commands stay
lock-free. A running serve process sees newly installed skills at its next
prompt snapshot or reload.

Sources:
  https://example.com/path/SKILL.md   one SKILL.md document
  github:owner/repo/path[@ref]        a directory in a GitHub repository
  owner/repo/path[@ref]               shorthand for github:
  official/<name-or-path>             the catalog embedded in the binary

Install flags:
  --ref REF           git ref/commit for GitHub sources (default: HEAD)
  --category NAME     require or set metadata.shelton.category
  --force             replace an existing local skill with the same name

Other flags:
  --json              print machine-readable JSON where supported
  --home DIR          Shelton home (default: $SHELTON_HOME or ~/.shelton)
  --profile NAME      Named profile (default: default)
  --config FILE       Explicit config.yaml path

Bundle create flags:
  --skill NAME        skill to include (repeatable, required)
  --description TEXT  bundle description
  --instruction TEXT  extra instruction inserted before the skills
  --force             replace an existing bundle file

"skills verify" exits 1 when an installed skill no longer matches its lock.
`

// runSkillsCommand implements `shelton skills`.
func runSkillsCommand(args []string) int {
	return runSkills(args, os.Stdout, os.Stderr)
}

func runSkills(args []string, out, errOut io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(errOut, skillsUsage)
		return 2
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(out, skillsUsage)
		return 0
	case "list":
		return runSkillsList(args[1:], out, errOut)
	case "install":
		return runSkillsInstall(args[1:], out, errOut)
	case "lock":
		return runSkillsLock(args[1:], out, errOut)
	case "verify":
		return runSkillsVerify(args[1:], out, errOut)
	case "bundle":
		return runSkillsBundle(args[1:], out, errOut)
	default:
		fmt.Fprintf(errOut, "unknown skills command %q\n\n", args[0])
		fmt.Fprint(errOut, skillsUsage)
		return 2
	}
}

type skillsFlags struct {
	home       string
	profile    string
	configFile string
	asJSON     bool
}

func addSkillsFlags(fs *flag.FlagSet, flags *skillsFlags) {
	fs.StringVar(&flags.home, "home", "", "Shelton home directory")
	fs.StringVar(&flags.profile, "profile", "", "Profile name")
	fs.StringVar(&flags.configFile, "config", "", "Explicit config.yaml path")
}

func addSkillsJSONFlag(fs *flag.FlagSet, flags *skillsFlags) {
	fs.BoolVar(&flags.asJSON, "json", false, "print JSON")
}

func (f skillsFlags) options() agentops.SkillsCLIOptions {
	return agentops.SkillsCLIOptions{Home: f.home, Profile: f.profile, ConfigFile: f.configFile}
}

func runSkillsList(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("skills list", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, skillsUsage) }
	var flags skillsFlags
	addSkillsFlags(fs, &flags)
	addSkillsJSONFlag(fs, &flags)
	parsed, operands := splitSkillsArgs(args)
	if err := fs.Parse(parsed); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(operands) > 0 {
		fmt.Fprintf(errOut, "unexpected argument %q\n", operands[0])
		return 2
	}
	service, err := agentops.OpenSkillsCLI(flags.options())
	if err != nil {
		fmt.Fprintf(errOut, "shelton skills: %v\n", err)
		return 1
	}
	entries, err := service.List()
	if err != nil {
		fmt.Fprintf(errOut, "shelton skills: %v\n", err)
		return 1
	}
	if flags.asJSON {
		return writeJSON(out, errOut, entries)
	}
	if len(entries) == 0 {
		fmt.Fprintln(out, "No skills installed.")
		return 0
	}
	table := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(table, "CATEGORY\tNAME\tSOURCE\tDESCRIPTION")
	for _, entry := range entries {
		source := string(entry.Source)
		if entry.ReadOnly {
			source += " (read-only)"
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", entry.Category, entry.Name, source, truncateText(entry.Description, 72))
	}
	_ = table.Flush()
	return 0
}

func runSkillsInstall(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("skills install", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, skillsUsage) }
	var flags skillsFlags
	addSkillsFlags(fs, &flags)
	addSkillsJSONFlag(fs, &flags)
	ref := fs.String("ref", "", "git ref")
	category := fs.String("category", "", "skill category")
	force := fs.Bool("force", false, "replace an existing skill")
	parsed, operands := splitSkillsArgs(args)
	if err := fs.Parse(parsed); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(operands) != 1 {
		fmt.Fprintln(errOut, "skills install requires exactly one source")
		return 2
	}
	release, err := lockProfileMutation(flags.home, flags.profile, flags.configFile)
	if err != nil {
		fmt.Fprintf(errOut, "shelton skills: %v\n", err)
		return 1
	}
	defer release()
	service, err := agentops.OpenSkillsCLI(flags.options())
	if err != nil {
		fmt.Fprintf(errOut, "shelton skills: %v\n", err)
		return 1
	}
	result, err := service.Install(context.Background(), hub.InstallRequest{
		Source:   operands[0],
		Ref:      *ref,
		Category: *category,
		Force:    *force,
	})
	if err != nil {
		fmt.Fprintf(errOut, "shelton skills install: %v\n", err)
		return 1
	}
	if flags.asJSON {
		return writeJSON(out, errOut, result)
	}
	fmt.Fprintf(out, "Installed %s at %s\n", result.Name, result.Path)
	fmt.Fprintf(out, "Source: %s (%s)\n", result.Source, result.Kind)
	fmt.Fprintf(out, "SHA256: %s\n", result.SHA256)
	fmt.Fprintf(out, "Files: %s\n", strings.Join(result.Files, ", "))
	if len(result.Missing) > 0 {
		fmt.Fprintf(out, "Missing references (not copied): %s\n", strings.Join(result.Missing, ", "))
	}
	return 0
}

func runSkillsLock(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("skills lock", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, skillsUsage) }
	var flags skillsFlags
	addSkillsFlags(fs, &flags)
	addSkillsJSONFlag(fs, &flags)
	parsed, operands := splitSkillsArgs(args)
	if err := fs.Parse(parsed); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(operands) > 0 {
		fmt.Fprintf(errOut, "unexpected argument %q\n", operands[0])
		return 2
	}
	release, err := lockProfileMutation(flags.home, flags.profile, flags.configFile)
	if err != nil {
		fmt.Fprintf(errOut, "shelton skills: %v\n", err)
		return 1
	}
	defer release()
	service, err := agentops.OpenSkillsCLI(flags.options())
	if err != nil {
		fmt.Fprintf(errOut, "shelton skills: %v\n", err)
		return 1
	}
	lock, err := service.Lock(context.Background())
	if err != nil {
		fmt.Fprintf(errOut, "shelton skills: %v\n", err)
		return 1
	}
	if flags.asJSON {
		return writeJSON(out, errOut, lock)
	}
	if len(lock.Skills) == 0 {
		fmt.Fprintln(out, "No Hub-locked skills.")
		return 0
	}
	table := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(table, "NAME\tPATH\tSHA256\tSCANNER")
	for _, entry := range lock.Skills {
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", entry.Name, entry.Path, entry.SHA256, entry.Scanner.Version)
	}
	_ = table.Flush()
	return 0
}

func runSkillsVerify(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("skills verify", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, skillsUsage) }
	var flags skillsFlags
	addSkillsFlags(fs, &flags)
	addSkillsJSONFlag(fs, &flags)
	parsed, operands := splitSkillsArgs(args)
	if err := fs.Parse(parsed); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(operands) > 0 {
		fmt.Fprintf(errOut, "unexpected argument %q\n", operands[0])
		return 2
	}
	service, err := agentops.OpenSkillsCLI(flags.options())
	if err != nil {
		fmt.Fprintf(errOut, "shelton skills: %v\n", err)
		return 1
	}
	results, err := service.Verify(context.Background())
	if err != nil {
		fmt.Fprintf(errOut, "shelton skills: %v\n", err)
		return 1
	}
	if flags.asJSON {
		if code := writeJSON(out, errOut, results); code != 0 {
			return code
		}
	} else if len(results) == 0 {
		fmt.Fprintln(out, "No Hub-locked skills.")
	} else {
		for _, result := range results {
			if result.OK {
				fmt.Fprintf(out, "OK   %s (%s)\n", result.Name, result.Path)
				continue
			}
			fmt.Fprintf(out, "FAIL %s (%s)\n", result.Name, result.Path)
			if len(result.Missing) > 0 {
				fmt.Fprintf(out, "     missing: %s\n", strings.Join(result.Missing, ", "))
			}
			if len(result.Extra) > 0 {
				fmt.Fprintf(out, "     extra: %s\n", strings.Join(result.Extra, ", "))
			}
			if len(result.Modified) > 0 {
				fmt.Fprintf(out, "     modified: %s\n", strings.Join(result.Modified, ", "))
			}
		}
	}
	for _, result := range results {
		if !result.OK {
			return 1
		}
	}
	return 0
}

func runSkillsBundle(args []string, out, errOut io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(errOut, skillsUsage)
		return 2
	}
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(out, skillsUsage)
		return 0
	case "list":
		return runSkillsBundleList(args[1:], out, errOut)
	case "show":
		return runSkillsBundleShow(args[1:], out, errOut)
	case "create":
		return runSkillsBundleCreate(args[1:], out, errOut)
	case "delete":
		return runSkillsBundleDelete(args[1:], out, errOut)
	default:
		fmt.Fprintf(errOut, "unknown skills bundle command %q\n", args[0])
		return 2
	}
}

func runSkillsBundleList(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("skills bundle list", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, skillsUsage) }
	var flags skillsFlags
	addSkillsFlags(fs, &flags)
	addSkillsJSONFlag(fs, &flags)
	parsed, operands := splitSkillsArgs(args)
	if err := fs.Parse(parsed); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(operands) > 0 {
		fmt.Fprintf(errOut, "unexpected argument %q\n", operands[0])
		return 2
	}
	service, err := agentops.OpenSkillsCLI(flags.options())
	if err != nil {
		fmt.Fprintf(errOut, "shelton skills: %v\n", err)
		return 1
	}
	bundles := service.Bundles()
	issues := service.BundleIssues()
	if flags.asJSON {
		return writeJSON(out, errOut, struct {
			Bundles []skillstore.Bundle      `json:"bundles"`
			Issues  []skillstore.BundleIssue `json:"issues,omitempty"`
		}{Bundles: bundles, Issues: issues})
	}
	if len(bundles) == 0 {
		fmt.Fprintln(out, "No bundles defined.")
	} else {
		table := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(table, "BUNDLE\tSKILLS\tDESCRIPTION")
		for _, bundle := range bundles {
			fmt.Fprintf(table, "%s\t%s\t%s\n", bundle.Slug, strings.Join(bundle.Skills, ","), truncateText(bundle.Description, 72))
		}
		_ = table.Flush()
	}
	for _, issue := range issues {
		fmt.Fprintf(errOut, "bundle %s: %s\n", issue.Path, issue.Message)
	}
	return 0
}

func runSkillsBundleShow(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("skills bundle show", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, skillsUsage) }
	var flags skillsFlags
	addSkillsFlags(fs, &flags)
	addSkillsJSONFlag(fs, &flags)
	parsed, operands := splitSkillsArgs(args)
	if err := fs.Parse(parsed); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(operands) != 1 {
		fmt.Fprintln(errOut, "skills bundle show requires exactly one bundle name")
		return 2
	}
	service, err := agentops.OpenSkillsCLI(flags.options())
	if err != nil {
		fmt.Fprintf(errOut, "shelton skills: %v\n", err)
		return 1
	}
	bundle, ok := skillstore.FindBundle(service.Bundles(), operands[0])
	if !ok {
		fmt.Fprintf(errOut, "bundle %q was not found\n", operands[0])
		return 1
	}
	if flags.asJSON {
		return writeJSON(out, errOut, bundle)
	}
	fmt.Fprintf(out, "Name: %s\n", bundle.Name)
	fmt.Fprintf(out, "Slug: %s\n", bundle.Slug)
	if bundle.Description != "" {
		fmt.Fprintf(out, "Description: %s\n", bundle.Description)
	}
	fmt.Fprintf(out, "Skills: %s\n", strings.Join(bundle.Skills, ", "))
	if bundle.Instruction != "" {
		fmt.Fprintf(out, "Instruction: %s\n", bundle.Instruction)
	}
	fmt.Fprintf(out, "Path: %s\n", bundle.Path)
	return 0
}

func runSkillsBundleCreate(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("skills bundle create", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, skillsUsage) }
	var flags skillsFlags
	addSkillsFlags(fs, &flags)
	addSkillsJSONFlag(fs, &flags)
	description := fs.String("description", "", "bundle description")
	instruction := fs.String("instruction", "", "bundle instruction")
	force := fs.Bool("force", false, "replace an existing bundle")
	var skills stringListFlag
	fs.Var(&skills, "skill", "skill to include (repeatable)")
	parsed, operands := splitSkillsArgs(args)
	if err := fs.Parse(parsed); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(operands) != 1 {
		fmt.Fprintln(errOut, "skills bundle create requires exactly one bundle name")
		return 2
	}
	if len(skills) == 0 {
		fmt.Fprintln(errOut, "skills bundle create requires at least one --skill")
		return 2
	}
	release, err := lockProfileMutation(flags.home, flags.profile, flags.configFile)
	if err != nil {
		fmt.Fprintf(errOut, "shelton skills: %v\n", err)
		return 1
	}
	defer release()
	service, err := agentops.OpenSkillsCLI(flags.options())
	if err != nil {
		fmt.Fprintf(errOut, "shelton skills: %v\n", err)
		return 1
	}
	bundle, err := service.CreateBundle(operands[0], *description, *instruction, skills, *force)
	if err != nil {
		fmt.Fprintf(errOut, "shelton skills bundle create: %v\n", err)
		return 1
	}
	if flags.asJSON {
		return writeJSON(out, errOut, bundle)
	}
	fmt.Fprintf(out, "Created bundle %s at %s\n", bundle.Slug, bundle.Path)
	return 0
}

func runSkillsBundleDelete(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("skills bundle delete", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, skillsUsage) }
	var flags skillsFlags
	addSkillsFlags(fs, &flags)
	parsed, operands := splitSkillsArgs(args)
	if err := fs.Parse(parsed); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(operands) != 1 {
		fmt.Fprintln(errOut, "skills bundle delete requires exactly one bundle name")
		return 2
	}
	release, err := lockProfileMutation(flags.home, flags.profile, flags.configFile)
	if err != nil {
		fmt.Fprintf(errOut, "shelton skills: %v\n", err)
		return 1
	}
	defer release()
	service, err := agentops.OpenSkillsCLI(flags.options())
	if err != nil {
		fmt.Fprintf(errOut, "shelton skills: %v\n", err)
		return 1
	}
	if err := service.DeleteBundle(operands[0]); err != nil {
		fmt.Fprintf(errOut, "shelton skills bundle delete: %v\n", err)
		return 1
	}
	fmt.Fprintf(out, "Deleted bundle %s\n", operands[0])
	return 0
}

func writeJSON(out, errOut io.Writer, value any) int {
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		fmt.Fprintf(errOut, "encode JSON: %v\n", err)
		return 1
	}
	fmt.Fprintln(out, string(encoded))
	return 0
}

func truncateText(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit-3]) + "..."
}

// splitSkillsArgs allows flags before or after positional operands. Boolean
// flags consume no value; value flags are listed explicitly so a following
// source or bundle name is never swallowed.
func splitSkillsArgs(args []string) (flags, operands []string) {
	valueFlags := map[string]bool{
		"home": true, "profile": true, "config": true,
		"ref": true, "category": true, "description": true,
		"instruction": true, "skill": true,
	}
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if arg == "-h" || arg == "--help" {
			flags = append(flags, arg)
			continue
		}
		if !strings.HasPrefix(arg, "-") {
			operands = append(operands, arg)
			continue
		}
		name := strings.TrimLeft(arg, "-")
		if eq := strings.IndexByte(name, '='); eq >= 0 {
			flags = append(flags, arg)
			continue
		}
		flags = append(flags, arg)
		if valueFlags[name] && index+1 < len(args) {
			index++
			flags = append(flags, args[index])
		}
	}
	return flags, operands
}
