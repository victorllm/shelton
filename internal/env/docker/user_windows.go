//go:build windows

package docker

// Windows Docker Desktop runs Linux containers, where a host numeric UID has
// no meaningful mapping. Use the image default instead.
func defaultUser() string { return "" }
