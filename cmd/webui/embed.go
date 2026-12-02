package main

import (
	"embed"
	"io/fs"
)

// frontendFS embeds the WebUI assets at compile time.
//
//go:embed all:frontend
var frontendFS embed.FS

// staticFS returns the embedded frontend rooted at the directory that
// contains index.html.
func staticFS() fs.FS {
	sub, err := fs.Sub(frontendFS, "frontend")
	if err != nil {
		return nil
	}
	return sub
}
