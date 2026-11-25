package main

import (
	"errors"
	"flag"
	"fmt"
	"os"

	"shelton/internal/config"
)

func runConfigCommand(args []string) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Print("usage: shelton config check [--home DIR] [--profile NAME] [--config FILE]\n")
		return 0
	}
	if args[0] != "check" {
		fmt.Fprintln(os.Stderr, "usage: shelton config check [--home DIR] [--profile NAME] [--config FILE]")
		return 2
	}

	fs := flag.NewFlagSet("config check", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	home := fs.String("home", "", "Shelton home directory")
	profile := fs.String("profile", "", "Profile name")
	configFile := fs.String("config", "", "Explicit config.yaml path")
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fmt.Fprintf(os.Stderr, "unexpected arguments: %v\n", fs.Args())
		return 2
	}

	res, err := config.LoadAndValidate(config.Options{
		Home:       *home,
		Profile:    *profile,
		ConfigFile: *configFile,
	})
	if res != nil {
		fmt.Printf("config:  %s\n", res.ConfigPath)
		if res.ConfigExists {
			fmt.Println("status:  found")
		} else {
			fmt.Println("status:  missing (using defaults)")
		}
		fmt.Printf("home:    %s\n", res.Paths.Home())
		fmt.Printf("profile: %s\n", res.Paths.Profile)
		for _, warning := range res.AllWarnings() {
			fmt.Printf("warning: %s\n", warning)
		}
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	fmt.Println("configuration ok")
	return 0
}
