package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"shelton/internal/app"
	"shelton/internal/config"
	"shelton/internal/update"
)

type updateCheckResult struct {
	Current  string `json:"current"`
	Latest   string `json:"latest"`
	Platform string `json:"platform"`
	Asset    string `json:"asset"`
	UpToDate bool   `json:"up_to_date"`
}

func runUpdateCommand(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	fs.SetOutput(errOut)
	check := fs.Bool("check", false, "Check for a newer release without installing")
	versionFlag := fs.String("version", "", "Install a specific tag instead of latest")
	yes := fs.Bool("yes", false, "Install without an interactive confirmation")
	restart := fs.Bool("restart", false, "Stop, back up and restart the local service after installing")
	baseURL := fs.String("base-url", "", "Release download directory override")
	binPath := fs.String("bin", "", "Binary path override")
	home := fs.String("home", "", "Shelton home directory")
	profile := fs.String("profile", "", "Profile name")
	configFile := fs.String("config", "", "Explicit config.yaml path")
	serviceName := fs.String("service", "shelton.service", "systemd --user service name")
	asJSON := fs.Bool("json", false, "JSON output")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(errOut, "usage: shelton update [--check] [--version TAG] [--yes] [--restart]")
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	target := strings.TrimSpace(*versionFlag)
	release, err := update.Resolve(ctx, update.Options{
		CurrentVersion: version, Version: target, BaseURL: *baseURL,
	})
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	current := strings.TrimSpace(version)
	upToDate := targetEqual(current, release.Tag) || versionNewer(current, release.Tag)
	if *check {
		result := updateCheckResult{
			Current: current, Latest: release.Tag,
			Platform: release.GOOS + "/" + release.GOARCH,
			Asset:    release.ArchiveName, UpToDate: upToDate,
		}
		if *asJSON {
			_ = json.NewEncoder(out).Encode(result)
		} else {
			fmt.Fprintf(out, "current: %s\nlatest:  %s\nplatform: %s\nasset:   %s\n",
				result.Current, result.Latest, result.Platform, result.Asset)
			if upToDate {
				fmt.Fprintln(out, "status:  up to date")
			} else {
				fmt.Fprintln(out, "status:  update available")
			}
		}
		return 0
	}
	if !*yes {
		fmt.Fprintf(errOut, "refusing to update without --yes (current %s, target %s)\n", current, release.Tag)
		return 2
	}
	artifact, err := update.Download(ctx, release, update.Options{})
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	defer os.RemoveAll(artifact.Dir)

	executable := strings.TrimSpace(*binPath)
	if executable == "" {
		executable, err = os.Executable()
		if err != nil {
			fmt.Fprintf(errOut, "error: resolve executable: %v\n", err)
			return 1
		}
	}
	service := update.SystemdUserService{Name: *serviceName}
	wasActive := service.Active(ctx)
	backupPath := ""
	if *restart {
		if err := service.Stop(ctx); err != nil {
			fmt.Fprintf(errOut, "error: stop service: %v\n", err)
			return 1
		}
		if err := update.WaitInactive(ctx, service, 15*time.Second); err != nil {
			fmt.Fprintf(errOut, "error: %v\n", err)
			return 1
		}
		backupPath, err = backupBeforeUpdate(ctx, *home, *profile, *configFile, release.Tag)
		if err != nil {
			_ = service.Start(context.Background())
			fmt.Fprintf(errOut, "error: backup profile: %v\n", err)
			return 1
		}
	}
	result, err := update.Install(artifact, executable)
	if err != nil {
		if *restart && wasActive {
			_ = service.Start(context.Background())
		}
		fmt.Fprintf(errOut, "error: install binary: %v\n", err)
		return 1
	}
	if !*restart {
		if *asJSON {
			_ = json.NewEncoder(out).Encode(map[string]any{
				"status": "installed", "version": release.Tag, "binary": result.Installed,
			})
		} else {
			fmt.Fprintf(out, "installed %s at %s\n", release.Tag, result.Installed)
			fmt.Fprintln(out, "restart the service to use it: systemctl --user restart shelton.service")
		}
		return 0
	}
	if err := service.Start(ctx); err != nil {
		rollbackUpdate(errOut, result, service)
		return 1
	}
	if err := waitUpdateHealthy(ctx, *home, *profile, *configFile, release.Tag); err != nil {
		fmt.Fprintf(errOut, "error: health check: %v\n", err)
		rollbackUpdate(errOut, result, service)
		return 1
	}
	if *asJSON {
		_ = json.NewEncoder(out).Encode(map[string]any{
			"status": "updated", "version": release.Tag, "binary": result.Installed,
			"backup": backupPath,
		})
	} else {
		fmt.Fprintf(out, "updated to %s\n", release.Tag)
		if backupPath != "" {
			fmt.Fprintf(out, "backup: %s\n", backupPath)
		}
	}
	return 0
}

func backupBeforeUpdate(ctx context.Context, home, profile, configFile, tag string) (string, error) {
	res, err := config.Load(config.Options{Home: home, Profile: profile, ConfigFile: configFile})
	if err != nil {
		return "", err
	}
	stamp := time.Now().UTC().Format("20060102T150405Z")
	out := filepath.Join(res.Paths.HomeDir, "backups", "pre-update-"+tag+"-"+stamp+".tar.gz")
	_, err = app.BackupCLI(ctx, app.BackupOptions{
		Home: home, Profile: profile, ConfigFile: configFile, Version: version, Out: out,
	})
	if err != nil {
		return "", err
	}
	return out, nil
}

func waitUpdateHealthy(ctx context.Context, home, profile, configFile, want string) error {
	client, _, err := app.OpenLocalClient(app.LocalClientOptions{
		Home: home, Profile: profile, ConfigFile: configFile,
	})
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		checkCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		report, checkErr := client.HealthReport(checkCtx)
		cancel()
		if checkErr == nil && report.Status == "ok" && report.Version == want {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	return fmt.Errorf("service did not report %s healthy", want)
}

func rollbackUpdate(errOut io.Writer, result update.Result, service update.ServiceManager) {
	fmt.Fprintln(errOut, "rolling back binary after failed update")
	if err := update.Restore(result.Previous, result.Installed); err != nil {
		fmt.Fprintf(errOut, "rollback restore failed: %v\n", err)
		return
	}
	if err := service.Start(context.Background()); err != nil {
		fmt.Fprintf(errOut, "rollback service start failed: %v\n", err)
	}
}

func targetEqual(current, target string) bool {
	return strings.TrimPrefix(strings.TrimSpace(current), "v") == strings.TrimPrefix(strings.TrimSpace(target), "v")
}

// versionNewer is deliberately conservative: it only recognizes dotted numeric
// versions. A dev/dirty build is always considered older than a release.
func versionNewer(current, latest string) bool {
	current = strings.TrimPrefix(strings.TrimSpace(current), "v")
	latest = strings.TrimPrefix(strings.TrimSpace(latest), "v")
	if current == "" || strings.ContainsAny(current, "-+") {
		return false
	}
	if current == latest {
		return true
	}
	var a, b [3]int
	if _, err := fmt.Sscanf(current, "%d.%d.%d", &a[0], &a[1], &a[2]); err != nil {
		return false
	}
	if _, err := fmt.Sscanf(latest, "%d.%d.%d", &b[0], &b[1], &b[2]); err != nil {
		return false
	}
	for i := 0; i < 3; i++ {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return true
}
