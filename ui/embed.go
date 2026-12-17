// Package ui embeds the no-build PWA assets served by the application.
package ui

import "embed"

//go:embed index.html app.js styles.css sw.js manifest.webmanifest icons
var FS embed.FS
