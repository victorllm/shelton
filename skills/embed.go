// Package skills embeds the official skill catalog shipped with the single
// Shelton binary. Hub imports resolve official/... identifiers from this
// filesystem; nothing is copied into a profile until an explicit install.
package skills

import "embed"

// Files contains the official catalog rooted at official/.
//
//go:embed all:official
var Files embed.FS
