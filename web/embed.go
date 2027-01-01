// Package web contains the page as it ships, with no build step.
package web

import "embed"

//go:embed *.js *.css *.woff2 *.svg *.png *.html manifest.json simulator
var Files embed.FS
