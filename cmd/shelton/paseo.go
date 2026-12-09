package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"shelton/internal/app"
)

type paseoDoctorCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
}

type paseoDoctorReport struct {
	Status string             `json:"status"`
	Checks []paseoDoctorCheck `json:"checks"`
}

type paseoConfigView struct {
	Agents struct {
		Providers map[string]struct {
			Command []string `json:"command"`
		} `json:"providers"`
	} `json:"agents"`
}

func runPaseoCommand(args []string, out, errOut io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(errOut, "usage: shelton paseo doctor [--paseo-config PATH]")
		return 2
	}
	switch args[0] {
	case "doctor":
		return runPaseoDoctor(args[1:], out, errOut)
	case "setup":
		return runPaseoSetup(args[1:], out, errOut)
	default:
		fmt.Fprintf(errOut, "unknown paseo command %q\n", args[0])
		return 2
	}
}

func runPaseoDoctor(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("paseo doctor", flag.ContinueOnError)
	fs.SetOutput(errOut)
	paseoConfig := fs.String("paseo-config", "", "Paseo config.json path")
	home := fs.String("home", "", "Shelton home (default: provider command)")
	profile := fs.String("profile", "", "Profile name")
	configFile := fs.String("config", "", "Explicit config.yaml path")
	socket := fs.String("socket", "", "Unix socket path override")
	serverURL := fs.String("server", "", "TCP local API base URL")
	token := fs.String("token", "", "TCP bearer token")
	tokenFile := fs.String("token-file", "", "TCP bearer token file")
	asJSON := fs.Bool("json", false, "JSON output")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(errOut, "usage: shelton paseo doctor [--paseo-config PATH]")
		return 2
	}
	report := paseoDoctorReport{Status: "ok"}
	add := func(name, status, detail string) {
		report.Checks = append(report.Checks, paseoDoctorCheck{Name: name, Status: status, Detail: detail})
		if status == "error" {
			report.Status = "error"
		}
	}

	path := strings.TrimSpace(*paseoConfig)
	if path == "" {
		homeDir, err := os.UserHomeDir()
		if err != nil {
			add("config", "error", err.Error())
			return writePaseoDoctor(out, errOut, report, *asJSON)
		}
		path = filepath.Join(homeDir, ".paseo", "config.json")
	}
	_, provider, err := readPaseoProvider(path)
	if err != nil {
		add("config", "error", err.Error())
		return writePaseoDoctor(out, errOut, report, *asJSON)
	}
	add("config", "ok", path)
	command := provider.Command
	if len(command) == 0 {
		add("provider", "error", "agents.providers.shelton.command is empty")
		return writePaseoDoctor(out, errOut, report, *asJSON)
	}
	add("provider", "ok", strings.Join(command, " "))
	if strings.TrimSpace(command[0]) == "" {
		add("binary", "error", "provider command is empty")
	} else if resolved, err := exec.LookPath(command[0]); err != nil {
		add("binary", "error", err.Error())
	} else {
		info, statErr := os.Stat(resolved)
		if statErr != nil {
			add("binary", "error", statErr.Error())
		} else if info.Mode().Perm()&0o111 == 0 {
			add("binary", "error", resolved+" is not executable")
		} else {
			add("binary", "ok", resolved)
		}
	}
	hasACP := false
	for _, arg := range command[1:] {
		if arg == "acp" {
			hasACP = true
			break
		}
	}
	if hasACP {
		add("acp_command", "ok", "acp")
	} else {
		add("acp_command", "warn", "provider command does not include acp")
	}

	targetHome := strings.TrimSpace(*home)
	if targetHome == "" {
		targetHome = providerHome(command)
	}
	client, endpoint, err := app.OpenLocalClient(app.LocalClientOptions{
		Home: targetHome, Profile: *profile, ConfigFile: *configFile,
		Socket: *socket, ServerURL: *serverURL, Token: *token, TokenFile: *tokenFile,
	})
	if err != nil {
		add("serve", "error", err.Error())
		return writePaseoDoctor(out, errOut, report, *asJSON)
	}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	health, healthErr := client.Health(ctx)
	cancel()
	if healthErr != nil {
		add("serve", "error", endpoint+": "+healthErr.Error())
		return writePaseoDoctor(out, errOut, report, *asJSON)
	}
	add("serve", "ok", endpoint+" version="+health.Version+" status="+health.Status)
	if health.Status != "ok" {
		add("health", "error", "runtime health status is "+health.Status)
	} else {
		add("health", "ok", "ok")
	}
	return writePaseoDoctor(out, errOut, report, *asJSON)
}

func runPaseoSetup(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("paseo setup", flag.ContinueOnError)
	fs.SetOutput(errOut)
	paseoConfig := fs.String("paseo-config", "", "Paseo config.json path")
	home := fs.String("home", "", "Shelton home for the provider command")
	write := fs.Bool("write", false, "Write the provider entry after backing up config.json")
	asJSON := fs.Bool("json", false, "JSON output")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(errOut, "usage: shelton paseo setup [--paseo-config PATH] [--home DIR] [--write]")
		return 2
	}
	path := strings.TrimSpace(*paseoConfig)
	if path == "" {
		homeDir, err := os.UserHomeDir()
		if err != nil {
			fmt.Fprintf(errOut, "error: %v\n", err)
			return 1
		}
		path = filepath.Join(homeDir, ".paseo", "config.json")
	}
	targetHome := strings.TrimSpace(*home)
	if targetHome == "" {
		if value := os.Getenv("SHELTON_HOME"); value != "" {
			targetHome = value
		} else if homeDir, err := os.UserHomeDir(); err == nil {
			targetHome = filepath.Join(homeDir, ".shelton")
		}
	}
	executable, err := os.Executable()
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	command := []any{executable, "acp"}
	if targetHome != "" {
		command = append(command, "--home", targetHome)
	}
	provider := map[string]any{
		"extends": "acp", "label": "Shelton", "description": "Local-first Go personal agent",
		"command": command, "options": map[string]any{"supportsMcpServers": false},
		"additionalModels": []any{},
	}
	if *asJSON {
		_ = json.NewEncoder(out).Encode(provider)
	} else {
		encoded, _ := json.MarshalIndent(provider, "", "  ")
		fmt.Fprintf(out, "provider shelton (%s):\n%s\n", path, encoded)
	}
	if !*write {
		fmt.Fprintln(out, "dry-run: pass --write to update the Paseo config")
		return 0
	}
	raw, err := os.ReadFile(path)
	var doc map[string]any
	if err != nil {
		if !os.IsNotExist(err) {
			fmt.Fprintf(errOut, "error: %v\n", err)
			return 1
		}
		doc = map[string]any{}
	} else if err := json.Unmarshal(raw, &doc); err != nil {
		fmt.Fprintf(errOut, "error: invalid Paseo config: %v\n", err)
		return 1
	}
	agents, _ := doc["agents"].(map[string]any)
	if agents == nil {
		agents = map[string]any{}
		doc["agents"] = agents
	}
	providers, _ := agents["providers"].(map[string]any)
	if providers == nil {
		providers = map[string]any{}
		agents["providers"] = providers
	}
	if existing, err := os.ReadFile(path); err == nil {
		backup := path + ".bak." + time.Now().UTC().Format("20060102T150405Z")
		if err := os.WriteFile(backup, existing, 0o600); err != nil {
			fmt.Fprintf(errOut, "error: backup Paseo config: %v\n", err)
			return 1
		}
	}
	providers["shelton"] = provider
	encoded, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		fmt.Fprintf(errOut, "error: encode Paseo config: %v\n", err)
		return 1
	}
	encoded = append(encoded, '\n')
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		fmt.Fprintf(errOut, "error: write Paseo config: %v\n", err)
		return 1
	}
	fmt.Fprintln(out, "updated Paseo provider shelton")
	return 0
}

func readPaseoProvider(path string) (paseoConfigView, struct {
	Command []string `json:"command"`
}, error) {
	var view paseoConfigView
	raw, err := os.ReadFile(path)
	if err != nil {
		return view, struct {
			Command []string `json:"command"`
		}{}, err
	}
	if err := json.Unmarshal(raw, &view); err != nil {
		return view, struct {
			Command []string `json:"command"`
		}{}, err
	}
	provider, ok := view.Agents.Providers["shelton"]
	if !ok {
		return view, struct {
			Command []string `json:"command"`
		}{}, errors.New("agents.providers.shelton is not configured")
	}
	return view, provider, nil
}

func providerHome(command []string) string {
	for index := 0; index+1 < len(command); index++ {
		if command[index] == "--home" {
			return strings.TrimSpace(command[index+1])
		}
		if strings.HasPrefix(command[index], "--home=") {
			return strings.TrimSpace(strings.TrimPrefix(command[index], "--home="))
		}
	}
	return ""
}

func writePaseoDoctor(out, errOut io.Writer, report paseoDoctorReport, asJSON bool) int {
	if asJSON {
		encoder := json.NewEncoder(out)
		encoder.SetIndent("", "  ")
		_ = encoder.Encode(report)
	} else {
		for _, check := range report.Checks {
			fmt.Fprintf(out, "%-12s %-5s %s\n", check.Name, check.Status, check.Detail)
		}
	}
	if report.Status == "error" {
		return 1
	}
	return 0
}
