// Package webui holds the built dashboard. `pnpm run build` in web/ writes
// it to public/; without a build, the server shows a short notice instead.
package webui

import (
	"embed"
	"io/fs"
)

//go:embed all:public
var files embed.FS

// FS returns the built dashboard files.
func FS() fs.FS {
	sub, err := fs.Sub(files, "public")
	if err != nil {
		panic(err)
	}
	return sub
}
