// Package web embeds the built SPA (run `npm run build` in this directory first).
package web

import "embed"

//go:embed all:dist
var Dist embed.FS
