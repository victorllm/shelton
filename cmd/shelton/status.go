package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"time"

	"shelton/internal/app"
	"shelton/internal/config"
	"shelton/internal/localapi"
	"shelton/internal/store/sqlite"
)

type statusReport struct {
	Status      string                 `json:"status"`
	Version     string                 `json:"version"`
	Home        string                 `json:"home"`
	Profile     string                 `json:"profile"`
	Serve       bool                   `json:"serve"`
	ServeError  string                 `json:"serve_error,omitempty"`
	Health      *localapi.HealthReport `json:"health,omitempty"`
	Database    *statusDatabase        `json:"database,omitempty"`
	DatabaseErr string                 `json:"database_error,omitempty"`
}

type statusDatabase struct {
	Path          string `json:"path"`
	SchemaVersion int    `json:"schema_version"`
	LatestVersion int    `json:"latest_version"`
	SizeBytes     int64  `json:"size_bytes"`
	WALBytes      int64  `json:"wal_bytes"`
}

func runStatusCommand(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(errOut)
	home := fs.String("home", "", "Shelton home directory")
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
		fmt.Fprintln(errOut, "usage: shelton status [--home DIR] [--profile NAME] [--socket PATH] [--json]")
		return 2
	}
	res, err := config.LoadAndValidate(config.Options{
		Home: *home, Profile: *profile, ConfigFile: *configFile,
	})
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	report := statusReport{
		Status: "ok", Version: version, Home: res.Paths.HomeDir, Profile: res.Paths.Profile,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if snapshot, inspectErr := sqlite.Inspect(ctx, res.Paths.StateDB()); inspectErr != nil {
		report.DatabaseErr = inspectErr.Error()
		report.Status = "error"
	} else {
		report.Database = &statusDatabase{
			Path: snapshot.Path, SchemaVersion: snapshot.SchemaVersion,
			LatestVersion: snapshot.LatestVersion, SizeBytes: snapshot.SizeBytes, WALBytes: snapshot.WALBytes,
		}
	}
	client, endpoint, clientErr := app.OpenLocalClient(app.LocalClientOptions{
		Home: *home, Profile: *profile, ConfigFile: *configFile,
		Socket: *socket, ServerURL: *serverURL, Token: *token, TokenFile: *tokenFile,
	})
	if clientErr != nil {
		report.ServeError = clientErr.Error()
		report.Status = "error"
	} else {
		defer client.CloseIdleConnections()
		health, healthErr := client.HealthReport(ctx)
		if healthErr != nil {
			report.ServeError = endpoint + ": " + healthErr.Error()
			report.Status = "error"
		} else {
			report.Serve = true
			report.Health = &health
			if health.Status != "ok" {
				report.Status = "error"
			}
		}
	}
	if *asJSON {
		encoder := json.NewEncoder(out)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(report); err != nil {
			fmt.Fprintf(errOut, "error: encode status: %v\n", err)
			return 1
		}
	} else {
		writeStatus(out, report)
	}
	if report.Status == "error" {
		return 1
	}
	return 0
}

func writeStatus(out io.Writer, report statusReport) {
	fmt.Fprintf(out, "version: %s\n", report.Version)
	fmt.Fprintf(out, "profile: %s (%s)\n", report.Profile, report.Home)
	if report.Serve {
		fmt.Fprintf(out, "serve: running %s\n", report.Health.Version)
	} else {
		fmt.Fprintf(out, "serve: not running (%s)\n", report.ServeError)
	}
	if report.Database != nil {
		fmt.Fprintf(out, "database: schema %d/%d, size=%dB, wal=%dB\n",
			report.Database.SchemaVersion, report.Database.LatestVersion,
			report.Database.SizeBytes, report.Database.WALBytes)
	} else {
		fmt.Fprintf(out, "database: unavailable (%s)\n", report.DatabaseErr)
	}
	if report.Health != nil {
		for _, check := range report.Health.Checks {
			fmt.Fprintf(out, "  %-16s %-5s %s\n", check.Name, check.Status, check.Detail)
		}
	}
}
