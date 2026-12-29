// Package web contains the page as it ships, with no build step.
package web

import "embed"

//go:embed *.js *.css *.woff2 *.svg *.png *.html
var Files embed.FS
