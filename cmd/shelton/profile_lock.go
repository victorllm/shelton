package main

import (
	"fmt"

	"shelton/internal/app/ops/backup"
	"shelton/internal/config"
)

// lockProfileMutation acquires the same exclusive profile lock used by serve,
// chat, backup and session administration before an offline command mutates
// profile files. Read-only commands do not call it.
func lockProfileMutation(home, profile, configFile string) (func(), error) {
	res, err := config.Load(config.Options{
		Home: home, Profile: profile, ConfigFile: configFile,
	})
	if err != nil {
		return nil, err
	}
	if err := res.Paths.EnsureDirs(); err != nil {
		return nil, fmt.Errorf("prepare profile directories: %w", err)
	}
	lock, err := backup.AcquireProfileLock(res.Paths, version)
	if err != nil {
		return nil, err
	}
	return func() { _ = lock.Close() }, nil
}
