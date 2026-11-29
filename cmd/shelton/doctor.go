package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"shelton/internal/app"
)

const doctorUsage = `Usage:
  shelton doctor [flags]

Check the profile configuration, permissions, database integrity, migrations,
profile lock and disk space. The command never starts the runtime and can run
while "shelton serve" is active.

Flags:
  --connectivity   probe the configured default model with one tiny request
  --json           print the report as JSON
  --home DIR       Shelton home (default: $SHELTON_HOME or ~/.shelton)
  --profile NAME   Named profile (default: default)
  --config FILE    Explicit config.yaml path

Exit status is 0 when no check failed, 1 when any check failed and 2 for a
usage error. Warnings do not change the exit status.
`

// runDoctorCommand implements `shelton doctor`.
func runDoctorCommand(args []string) int {
	return runDoctor(args, os.Stdout, os.Stderr)
}

func runDoctor(args []string, out, errOut io.Writer) int {
	if len(args) == 1 && args[0] == "help" {
		fmt.Fprint(out, doctorUsage)
		return 0
	}
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, doctorUsage) }
	home := fs.String("home", "", "Shelton home directory")
	profile := fs.String("profile", "", "Profile name")
	configFile := fs.String("config", "", "Explicit config.yaml path")
	connectivity := fs.Bool("connectivity", false, "probe the default model")
	asJSON := fs.Bool("json", false, "print JSON")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(errOut, "unexpected argument %q\n\n", fs.Arg(0))
		fmt.Fprint(errOut, doctorUsage)
		return 2
	}

	report, err := app.RunDoctor(context.Background(), app.DoctorOptions{
		Home:         *home,
		Profile:      *profile,
		ConfigFile:   *configFile,
		Connectivity: *connectivity,
	})
	if err != nil {
		fmt.Fprintf(errOut, "shelton doctor: %v\n", err)
		return 1
	}
	if *asJSON {
		encoded, encodeErr := json.MarshalIndent(report, "", "  ")
		if encodeErr != nil {
			fmt.Fprintf(errOut, "shelton doctor: %v\n", encodeErr)
			return 1
		}
		fmt.Fprintln(out, string(encoded))
	} else {
		writeDoctorReport(out, report)
	}
	if report.HasErrors() {
		return 1
	}
	return 0
}

func writeDoctorReport(out io.Writer, report app.DoctorReport) {
	fmt.Fprintf(out, "Profile: %s\n", report.Profile)
	counts := map[string]int{}
	errorsFound := false
	for _, check := range report.Checks {
		counts[check.Status]++
		if check.Status == app.DoctorError {
			errorsFound = true
		}
		status := check.Status
		if len(status) < 5 {
			status += " "
		}
		fmt.Fprintf(out, "[%s] %s: %s\n", status, check.Name, check.Detail)
	}
	fmt.Fprintf(out, "\nResult: %d ok, %d warning(s), %d error(s), %d skipped\n",
		counts[app.DoctorOK], counts[app.DoctorWarn], counts[app.DoctorError], counts[app.DoctorSkip])
	if errorsFound {
		fmt.Fprintln(out, "Doctor found problems that need attention.")
	} else {
		fmt.Fprintln(out, "Doctor found no blocking problems.")
	}
}
