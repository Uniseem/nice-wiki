//go:build singlefile

package main

import (
	"embed"
	"io/fs"
)

//go:embed all:payload
var embedded embed.FS

func bundle() fs.FS {
	files, _ := fs.Sub(embedded, "payload")
	return files
}
