//go:build console

package console

import (
	"embed"
	"io/fs"
)

//go:embed dist
var dist embed.FS

func Assets() fs.FS { a, _ := fs.Sub(dist, "dist"); return a }
