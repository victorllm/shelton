package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"shelton/internal/config"
	"shelton/internal/gateway/pairing"
)

const pairingUsage = `Usage:
  shelton pairing list [flags]
  shelton pairing approve [flags] <platform> <code>
  shelton pairing revoke [flags] <platform> <user-id>

Manage DM pairing grants used by messaging gateways. Codes are short-lived and
are never written to logs. Approving a code adds the requesting user to the
platform pairing allowlist.

Flags:
  --home DIR                  Shelton home (default: $SHELTON_HOME or ~/.shelton)
  --profile NAME              Named profile (default: default)
`

func runPairingCommand(args []string) int {
	return runPairing(args, os.Stdout, os.Stderr)
}

// runPairing implements `shelton pairing`. It returns 0 on success, 1 on
// operational errors (including an unknown code) and 2 on usage errors.
func runPairing(args []string, out, errOut io.Writer) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(out, pairingUsage)
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	action := args[0]
	switch action {
	case "list", "approve", "revoke":
	default:
		fmt.Fprintf(errOut, "unknown pairing command %q\n\n", action)
		fmt.Fprint(errOut, pairingUsage)
		return 2
	}

	fs := flag.NewFlagSet("pairing "+action, flag.ContinueOnError)
	fs.SetOutput(errOut)
	fs.Usage = func() { fmt.Fprint(errOut, pairingUsage) }
	home := fs.String("home", "", "Shelton home directory")
	profile := fs.String("profile", "", "Profile name")
	flags, operands := splitPairingArgs(args[1:])
	if err := fs.Parse(flags); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	switch action {
	case "list":
		if len(operands) != 0 {
			fmt.Fprintln(errOut, "usage: shelton pairing list")
			return 2
		}
	case "approve":
		if len(operands) != 2 {
			fmt.Fprintln(errOut, "usage: shelton pairing approve <platform> <code>")
			return 2
		}
	case "revoke":
		if len(operands) != 2 {
			fmt.Fprintln(errOut, "usage: shelton pairing revoke <platform> <user-id>")
			return 2
		}
	}

	if action != "list" {
		release, err := lockProfileMutation(*home, *profile, "")
		if err != nil {
			fmt.Fprintf(errOut, "error: %v\n", err)
			return 1
		}
		defer release()
	}
	paths, err := config.ResolvePaths(config.PathOptions{Home: *home, Profile: *profile})
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}
	store, err := pairing.Open(paths.PairingFile())
	if err != nil {
		fmt.Fprintf(errOut, "error: %v\n", err)
		return 1
	}

	ctx := context.Background()
	switch action {
	case "list":
		pending, approved, err := store.List(ctx)
		if err != nil {
			fmt.Fprintf(errOut, "error: %v\n", err)
			return 1
		}
		fmt.Fprintln(out, "pending:")
		if len(pending) == 0 {
			fmt.Fprintln(out, "  (none)")
		}
		for _, entry := range pending {
			fmt.Fprintf(out, "  %s  user %s%s  expires %s\n",
				entry.Platform, entry.UserID, nameSuffix(entry.UserName),
				entry.ExpiresAt.UTC().Format(time.RFC3339))
		}
		fmt.Fprintln(out, "approved:")
		if len(approved) == 0 {
			fmt.Fprintln(out, "  (none)")
		}
		for _, entry := range approved {
			fmt.Fprintf(out, "  %s  user %s%s  approved %s\n",
				entry.Platform, entry.UserID, nameSuffix(entry.UserName),
				entry.ApprovedAt.UTC().Format(time.RFC3339))
		}
		return 0
	case "approve":
		approval, err := store.Approve(ctx, operands[0], operands[1])
		if err != nil {
			fmt.Fprintf(errOut, "error: %v\n", pairingError(err))
			return 1
		}
		fmt.Fprintf(out, "approved %s user %s%s\n",
			approval.Platform, approval.UserID, nameSuffix(approval.UserName))
		return 0
	case "revoke":
		removed, err := store.Revoke(ctx, operands[0], operands[1])
		if err != nil {
			fmt.Fprintf(errOut, "error: %v\n", pairingError(err))
			return 1
		}
		if !removed {
			fmt.Fprintf(errOut, "no pairing entry for %s user %s\n", operands[0], operands[1])
			return 1
		}
		fmt.Fprintf(out, "revoked %s user %s\n", operands[0], operands[1])
		return 0
	default:
		return 2
	}
}

// splitPairingArgs allows flags before or after the positional operands,
// matching the documented usage while keeping the standard flag package.
func splitPairingArgs(args []string) (flags, operands []string) {
	for index := 0; index < len(args); index++ {
		arg := args[index]
		switch {
		case arg == "--home" || arg == "-home" || arg == "--profile" || arg == "-profile":
			flags = append(flags, arg)
			if index+1 < len(args) {
				index++
				flags = append(flags, args[index])
			}
		case strings.HasPrefix(arg, "--home=") || strings.HasPrefix(arg, "-home=") ||
			strings.HasPrefix(arg, "--profile=") || strings.HasPrefix(arg, "-profile=") ||
			arg == "-h" || arg == "--help":
			flags = append(flags, arg)
		default:
			operands = append(operands, arg)
		}
	}
	return flags, operands
}

func nameSuffix(name string) string {
	if name == "" {
		return ""
	}
	return " (" + name + ")"
}

func pairingError(err error) error {
	switch {
	case errors.Is(err, pairing.ErrAlreadyApproved):
		return errors.New("user is already approved")
	case errors.Is(err, pairing.ErrInvalidCode):
		return errors.New("pairing code is invalid or expired")
	case errors.Is(err, pairing.ErrLocked):
		return fmt.Errorf("pairing approvals are locked after repeated failures: %w", err)
	case errors.Is(err, pairing.ErrPendingLimit):
		return errors.New("too many pending pairing requests; approve or revoke one first")
	default:
		return err
	}
}
