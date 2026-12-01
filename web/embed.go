// Package web embeds the Shelton dashboard static assets so the single binary
// can serve the UI without a second deployment artifact.
package web

import "embed"

// Files contains the dashboard assets under static/.
//
//go:embed static
var Files embed.FS
