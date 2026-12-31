package relay

import (
	"context"
	"database/sql"
	"log/slog"
	"maps"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/oai404iao/ai_gateway/internal/body"
	"github.com/oai404iao/ai_gateway/internal/clientinfo"
	"github.com/oai404iao/ai_gateway/internal/diagnostics"
	"github.com/oai404iao/ai_gateway/internal/ledger"
	"github.com/oai404iao/ai_gateway/internal/requestlog"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/sessionheader"
	"github.com/oai404iao/ai_gateway/internal/ws"
)

type Service struct {
	DownstreamWSIdle   time.Duration
	UploadIdleTimeout  time.Duration
	uploadTimeouts     atomic.Uint64
	MaxDownstreamWS    int
	CancelDrainTimeout time.Duration
	WSDialTimeout      time.Duration
	gate               sync.Mutex
	handlers           sync.WaitGroup
	accepting          context.Context
	stopAdmission      context.CancelFunc
	Lifetime           context.Context
	shutdown           context.Context
	stop               context.CancelFunc
	forced             atomic.Uint64
	ProxyLog           *slog.Logger
	MetricsLog         *slog.Logger
	ReportFailure      func(*routing.DisableBinding, int, string)
	DisableQueue       func() (int, int)
	routed             atomic.Int64
	drainMu            sync.Mutex
	draining           int
	drainStops         map[string]uint64
	Diagnostics        *diagnostics.Store
	Runtime            *routing.Runtime
	State              *routing.State
	DB                 *sql.DB
	SQLite             bool
	Ledger             ledger.Pipeline
	TransportSocket    string
	ImageSpool         body.Spool
	ImageDir           string
	ImageMemory        int64
	Logs               *requestlog.Writer
	clients            clientRegistry
	bindings           bindings
	sessions           sessionActivity
	formatWindow       func(time.Time) int64
	sockets            *ws.Handler
	settingsMu         sync.Mutex
}

type Load struct {
	UploadTimeouts uint64
	Draining       int
	DrainStops     map[string]uint64
	Routing        routing.Stats
	Routed         int64
	Affinity       int
	HTTPPool       HTTPPoolStats
	WebSocket      ws.Stats
	Continuation   ws.BridgeStats
	Ledger         ledger.Stats
}

func (s *Service) Load() Load {
	l := Load{UploadTimeouts: s.uploadTimeouts.Load(), Routing: s.State.Stats(s.Runtime.Current()), Routed: s.routed.Load(), WebSocket: s.sockets.Stats()}
	s.drainMu.Lock()
	l.Draining, l.DrainStops = s.draining, maps.Clone(s.drainStops)
	s.drainMu.Unlock()
	l.HTTPPool = s.HTTPPoolStats()
	l.Continuation = s.sockets.BridgeStats()
	l.Ledger = s.Ledger.Stats()
	s.bindings.mu.Lock()
	now := time.Now()
	for _, v := range s.bindings.entries {
		if now.Before(v.expires) {
			l.Affinity++
		}
	}
	s.bindings.mu.Unlock()
	return l
}

func (s *Service) Handler() http.Handler {
	if s.formatWindow == nil {
		s.formatWindow = sessionheader.Window
	}
	if s.UploadIdleTimeout == 0 {
		s.UploadIdleTimeout = 30 * time.Second
	}
	if s.ProxyLog == nil {
		s.ProxyLog = slog.New(slog.DiscardHandler)
	}
	if s.MetricsLog == nil {
		s.MetricsLog = slog.New(slog.DiscardHandler)
	}
	if s.Lifetime == nil {
		s.Lifetime = context.Background()
	}
	s.accepting, s.stopAdmission = context.WithCancel(s.Lifetime)
	s.shutdown, s.stop = context.WithCancel(s.Lifetime)
	s.Logs = requestlog.New(s.DB, s.SQLite, &s.Ledger)
	s.State = s.Runtime.State()
	s.Ledger.OnSettled = s.State.Settled

	m := http.NewServeMux()
	m.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	m.HandleFunc("GET /v1/models", s.models)
	for path, op := range map[string]string{"/v1/responses": "responses", "/v1/chat/completions": "chat_completion", "/v1/alpha/search": "web_search", "/v1/images/generations": "images_generation", "/v1/images/edits": "images_edit", "/v1/messages": "anthropic_messages"} {
		m.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) { s.forward(w, r, op) })
	}
	m.HandleFunc("POST /v1beta/models/{target}", s.forwardGemini)
	m.HandleFunc("POST /v1/models/{target}", s.forwardGemini)
	s.sockets = ws.New(ws.Config{MaxSessions: s.MaxDownstreamWS, CancelDrainTimeout: s.CancelDrainTimeout, DialTimeout: s.WSDialTimeout, Authenticate: func(r *http.Request, upgrade bool) (string, error) {
		snap, k, e := s.authenticate(r)
		if e != nil {
			return "", e
		}
		if !upgrade {
			return wsSubject(k), nil
		}
		client := clientinfo.Identify(r.Header)
		s.traceClient("websocket_upgrade", client)
		for _, route := range snap.Routes {
			if route.Operation == "responses-ws" && s.State.Available(route, k, client) {
				return wsSubject(k), nil
			}
		}
		return "", problem("websocket_unavailable")
	}, Admit: s.admitWS, NewInput: s.State.NewInput, DownstreamIdle: s.DownstreamWSIdle})
	s.Runtime.SetReconciler(func(snap *routing.Snapshot) {
		s.State.Reconcile(snap)
		s.bindings.reconcile(snap)
	})
	s.Runtime.SetPublished(func(snap *routing.Snapshot) func() {
		closeHTTP := s.clients.publish(snap)
		closeWS := s.sockets.Reconcile(snap)
		return func() {
			if closeHTTP != nil {
				closeHTTP()
			}
			if closeWS != nil {
				closeWS()
			}
		}
	})
	m.Handle("GET /v1/responses", s.sockets)
	next := compression(m)
	return guardUploads(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" && (r.Method == "GET" || r.Method == "HEAD") {
			m.ServeHTTP(w, r)
			return
		}
		s.gate.Lock()
		if s.Runtime.Stopped() {
			s.gate.Unlock()
			reject(w, ws.ShuttingDown())
			return
		}
		s.handlers.Add(1)
		s.gate.Unlock()
		defer s.handlers.Done()
		next.ServeHTTP(w, r)
	}))
}

func (s *Service) traceClient(op string, client clientinfo.Client) {
	s.ProxyLog.Debug("proxy_client_identified", "operation", op, "client_kind", client.Kind, "client_conflict", client.Conflict)
}

func (s *Service) BeginDrain() {
	s.gate.Lock()
	s.Runtime.StopDispatch()
	s.Ledger.StopAdmissions()
	s.gate.Unlock()
	s.stopAdmission()
	s.sockets.BeginDrain()
}

// Wait is safe after BeginDrain, including for requests hijacked by WebSocket.
func (s *Service) Wait() { s.handlers.Wait() }

func (s *Service) Forced() uint64 { return s.forced.Load() }

func (s *Service) ForceClose() {
	s.stop()
	s.sockets.ForceClose()
}

func (s *Service) Close() {
	s.BeginDrain()
	s.ForceClose()
	s.Wait()
	s.sockets.Close()
	s.clients.close()
}

func (s *Service) Drain(ctx context.Context) error {
	err := s.Ledger.Drain(ctx, s.DB, s.SQLite)
	s.Logs.Drain(ctx)
	return err
}

func (s *Service) Publish(ctx context.Context) error {
	s.Runtime.BeginChange()(routing.Committed)
	return s.Reload(ctx)
}
func (s *Service) Reload(ctx context.Context) error {
	ctx, cancel := routing.CompletionContext(ctx, 15*time.Second)
	defer cancel()
	if err := s.Runtime.Reload(ctx, s.DB, s.SQLite); err != nil {
		return err
	}
	s.applySettings()
	return nil
}

func (s *Service) applySettings() {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	cfg := s.Runtime.Current().Settings
	if cfg.Limits.WS == 0 {
		return
	}
	if s.Diagnostics != nil && s.Diagnostics.SetRetention(cfg.Diagnostics.Days) != nil {
		slog.Warn("diagnostic retention update failed")
	}
}

func (s *Service) RunReload(ctx context.Context, interval time.Duration) {
	for ctx.Err() == nil {
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
		if ctx.Err() != nil {
			return
		}
		if s.MetricsLog.Enabled(ctx, slog.LevelInfo) {
			l := s.Ledger.Stats()
			logs := s.Logs.Stats()
			s.MetricsLog.Info("accounting metrics", "pending_financial_retries", l.Pending, "settled_total", l.Settled, "settlement_failures_total", l.SettlementFailures, "accounting_available", l.Available, "queue_depth", logs.Depth, "queue_capacity", requestlog.Capacity, "written_total", logs.Written, "dropped_total", logs.Dropped, "write_failures_total", logs.Failures)
		}
		round, cancel := context.WithTimeout(ctx, 15*time.Second)
		err := s.Runtime.Reload(round, s.DB, s.SQLite)
		cancel()
		if err == nil {
			s.applySettings()
		} else if ctx.Err() == nil {
			slog.Error("configuration rejected; retaining previous snapshot")
		}
	}
}

func (s *Service) RunRetries(schedule, lifetime context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-schedule.Done():
			return
		case <-tick.C:
			if schedule.Err() != nil {
				return
			}
			_ = s.Ledger.Retry(lifetime, s.DB, s.SQLite)
		}
	}
}
