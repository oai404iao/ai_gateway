package migrations

import "embed"

// 0003 intentionally consolidates egress on the credential. Deployments use
// one active proxy per credential: OAuth wins, then the first proxied channel
// by ID. Conflicting or disabled legacy bindings are outside that assumption.
// Keep the checksummed SQL unchanged for databases that already ran it.
//
//go:embed *.sql sqlite/*.sql
var Files embed.FS
