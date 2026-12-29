package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

func (g *runningGateway) shutdown(trigger string, failure error, graceBudget, drainBudget time.Duration) error {
	s := g.service
	serverCtx := s.Lifetime
	started := time.Now()
	graceEnd := started.Add(graceBudget)
	grace, end := context.WithDeadline(serverCtx, graceEnd)
	defer end()
	s.BeginDrain()
	if g.admin != nil {
		g.admin.Stop()
		g.wg.Go(g.admin.Wait)
	}
	g.stop()
	g.probes.StopReports()
	defer time.AfterFunc(2*time.Second, g.stopReports).Stop()
	var requests sync.WaitGroup
	shutdownErrors := make(chan error, len(g.servers))
	for _, srv := range g.servers {
		requests.Go(func() {
			if err := srv.Shutdown(grace); err != nil && !errors.Is(err, context.DeadlineExceeded) {
				shutdownErrors <- err
			}
		})
	}
	requests.Go(s.Wait)
	requests.Go(func() { <-g.probeDone })
	quiet := make(chan struct{})
	go func() { requests.Wait(); close(quiet) }()
	inFlight, wsRounds := s.State.ActiveRequests()
	slog.Info("gateway draining", "trigger", trigger, "grace", graceBudget,
		"active_requests", inFlight, "ws_rounds", wsRounds, "pending_retries", s.Ledger.Stats().Pending)
	select {
	case <-quiet:
	case <-grace.Done():
	}
	stopping := time.Now()
	if stopping.After(graceEnd) {
		stopping = graceEnd
	}
	deadline := stopping.Add(drainBudget)
	drain, finish := context.WithDeadline(serverCtx, deadline)
	defer finish()
	if grace.Err() != nil {
		s.ForceClose()
		g.forceProbes()
		for _, srv := range g.servers {
			g.wg.Go(func() { srv.Close() })
		}
		slog.Warn("gateway request grace expired", "elapsed", time.Since(started))
	}
	pending := s.Ledger.Outstanding()
	slog.Info("gateway stopping", "grace_elapsed", stopping.Sub(started), "drain_budget", drainBudget,
		"pending_first", len(pending.First), "pending_retries", len(pending.Retry))

	// Keep periodic retries alive through the last producer, then transfer sole
	// ownership to Drain. Even driver and transport closes share this deadline.
	done := make(chan error, 1)
	go func() {
		<-quiet
		g.stopRetries()
		<-g.retryDone
		err := s.Ledger.Drain(drain, s.DB, s.SQLite)
		g.wg.Wait()
		close(g.failures)
		for e := range g.failures {
			if !errors.Is(e, http.ErrServerClosed) {
				err = errors.Join(err, e)
			}
		}
		close(shutdownErrors)
		for e := range shutdownErrors {
			err = errors.Join(err, e)
		}
		if n, _ := g.probes.QueueLoad(); n > 0 || g.probes.DroppedReports() > 0 {
			slog.Warn("automatic disable reports discarded", "queued", n, "dropped", g.probes.DroppedReports())
		}
		// Reserve time to close the pools, database and lock even if diagnostics stall.
		optionalBudget := min(2*time.Second, time.Until(deadline)/2)
		optional, cancel := context.WithTimeout(drain, optionalBudget)
		if err == nil {
			flush, endFlush := context.WithTimeout(optional, optionalBudget/2)
			s.Logs.Drain(flush)
			endFlush()
		}
		s.Logs.Shutdown(optional)
		if s.Diagnostics != nil {
			s.Diagnostics.Shutdown(optional)
		}
		cancel()
		if lost := s.Logs.Stats().Dropped; lost > 0 {
			slog.Warn("request logs discarded", "dropped", lost)
		}
		s.Close()
		if drain.Err() == nil {
			err = errors.Join(err, g.release())
		}
		done <- err
	}()
	select {
	case err := <-done:
		failure = errors.Join(failure, err)
	case <-drain.Done():
	}
	reason := "complete"
	if failure != nil {
		reason = "failure"
	}
	if drain.Err() != nil {
		reason = "deadline"
		failure = errors.Join(failure, errors.New("gateway shutdown deadline exceeded"))
	}
	// Snapshot before cancellation turns an interrupted first write into a retry.
	pending = s.Ledger.Outstanding()
	g.terminate()
	if n := len(pending.First) + len(pending.Retry) + len(pending.UnknownAdmissions); n != 0 {
		logger(slog.LevelError).Error("gateway accounting unfinished", "unfinished", n,
			"pending_first", len(pending.First), "first_ids", pending.First,
			"pending_retries", len(pending.Retry), "retry_ids", pending.Retry,
			"unknown_admissions", len(pending.UnknownAdmissions), "unknown_ids", pending.UnknownAdmissions)
	}
	slog.Info("gateway stopped", "reason", reason, "trigger", trigger, "forced", s.Forced()+g.probes.Forced(),
		"drain_elapsed", time.Since(stopping), "elapsed", time.Since(started))
	return failure
}
