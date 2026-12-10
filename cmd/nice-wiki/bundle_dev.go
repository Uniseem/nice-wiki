//go:build !singlefile

package main

import "io/fs"

func bundle() fs.FS { return nil }
