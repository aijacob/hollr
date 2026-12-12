// Package web embeds the browser apps (agent app, chat widget, portal) so
// Hollr ships as one binary.
package web

import "embed"

//go:embed app widget portal
var FS embed.FS
