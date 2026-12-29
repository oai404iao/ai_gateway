package main

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/oai404iao/ai_gateway/internal/config"
	"github.com/oai404iao/ai_gateway/internal/console"
	"github.com/oai404iao/ai_gateway/internal/oauth"
	"github.com/oai404iao/ai_gateway/internal/probe"
	"github.com/oai404iao/ai_gateway/internal/rankings"
	"github.com/oai404iao/ai_gateway/internal/relay"
	"github.com/oai404iao/ai_gateway/internal/routing"
)

type runningGateway struct {
	service *relay.Service
	admin   *console.Console
	probes  *probe.Worker
	servers []*http.Server
	release func() error

	stop, terminate                       context.CancelFunc
	forceProbes, stopReports, stopRetries context.CancelFunc
	probeDone, retryDone                  chan struct{}
	failures                              chan error
	wg                                    sync.WaitGroup
}

func (g *runningGateway) run(ctx, work context.Context, c config.Config, listeners []net.Listener) error {
	s := g.service
	serverCtx := s.Lifetime
	slog.Info("gateway ready", "version", version, "address", c.Server.Address(), "console", c.Console.Enabled)
	active, forceProbes := context.WithCancel(serverCtx)
	defer forceProbes()
	reports, stopReports := context.WithCancel(serverCtx)
	defer stopReports()
	retries, stopRetries := context.WithCancel(serverCtx)
	defer stopRetries()
	g.probeDone = make(chan struct{})
	g.retryDone = make(chan struct{})
	g.forceProbes, g.stopReports, g.stopRetries = forceProbes, stopReports, stopRetries
	g.wg.Go(func() { defer close(g.probeDone); g.probes.Run(work, active) })
	g.wg.Go(func() { g.probes.RunReports(reports) })
	g.wg.Go(func() { rankings.Run(work, s.DB, s.SQLite) })
	g.wg.Go(func() { oauth.Run(routing.WithRuntime(work, s.Runtime), s.DB, s.SQLite, c.Transport.Socket, s.Reload) })
	g.wg.Go(func() { s.RunReload(work, time.Duration(c.Runtime.Interval)*time.Second) })
	go func() { defer close(g.retryDone); s.RunRetries(retries, serverCtx) }()
	g.failures = make(chan error, len(g.servers))
	var failure error
	for i, srv := range g.servers {
		g.wg.Go(func() { g.failures <- srv.Serve(listeners[i]) })
	}
	trigger := "signal"
	select {
	case <-ctx.Done():
		if s.Runtime.Stopped() {
			trigger = "lock_lost"
		}
	case failure = <-g.failures:
		trigger = "listener_failure"
	}
	return g.shutdown(trigger, failure, time.Duration(c.Server.Grace)*time.Second, time.Duration(c.Log.Drain)*time.Second)
}
