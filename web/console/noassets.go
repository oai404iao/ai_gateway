//go:build !console

package console

import "io/fs"

func Assets() fs.FS { return nil }
