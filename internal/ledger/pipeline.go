package ledger

import "sync/atomic"

// Pipeline counts newly committed rows, not attempts to replay the same UUID.
type Pipeline struct {
	ingress, projected, deferred, settled                   atomic.Uint64
	ingressFailures, projectionFailures, settlementFailures atomic.Uint64
}

type Stats struct {
	Ingress, Projected, Deferred, Settled                   uint64
	IngressFailures, ProjectionFailures, SettlementFailures uint64
}

func (p *Pipeline) Stats() Stats {
	return Stats{
		Ingress:            p.ingress.Load(),
		Projected:          p.projected.Load(),
		Deferred:           p.deferred.Load(),
		Settled:            p.settled.Load(),
		IngressFailures:    p.ingressFailures.Load(),
		ProjectionFailures: p.projectionFailures.Load(),
		SettlementFailures: p.settlementFailures.Load(),
	}
}
