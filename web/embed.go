// Package web holds the front-end pages, embedded into the server binary.
package web

import "embed"

//go:embed *.html assets
var FS embed.FS
