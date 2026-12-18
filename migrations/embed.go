package migrations

import "embed"

//go:embed *.sql sqlite/*.sql
var Files embed.FS
