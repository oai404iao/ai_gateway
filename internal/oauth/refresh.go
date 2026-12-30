package oauth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/audit"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/maintenance"
	"github.com/oai404iao/ai_gateway/internal/provider"
	"github.com/oai404iao/ai_gateway/internal/provider/builtin"
	"github.com/oai404iao/ai_gateway/internal/quota"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/target"
	"github.com/oai404iao/ai_gateway/internal/transport"
)

type managed struct {
	networkPolicy
	id, access, refresh              string
	account, user                    *string
	kind, authKind, header, revision string
	raw                              []byte
	impl                             provider.Registration
	input                            provider.Account
	generation                       int64
	scope                            string
}

var operations sync.Map
var errUnsupported = errors.New("unsupported operation")
var errStorage = errors.New("credential storage failed")
var errReauth = errors.New("credential requires reauthorization")

const liveCredentials = ` FROM upstream_credentials u
 LEFT JOIN oauth_credentials c ON u.kind='oauth' AND c.credential_id=u.id AND c.provider_kind=u.provider_kind`
const enabledCredentials = ` u.enabled AND u.deleted_at IS NULL AND (u.kind!='oauth' OR (c.credential_id IS NOT NULL AND c.deleted_at IS NULL))`

// Check the prepared sender when claiming an irreversible operation. Comparing
// just the nullable override misses a concurrent system default change.
const currentNetwork = `EXISTS (SELECT 1 FROM upstream_credentials WHERE id=$1 AND enabled AND deleted_at IS NULL
 AND proxy_id IS NOT DISTINCT FROM $2 AND coalesce(transport_kind,
 (SELECT value->'upstream'->>'default_transport' FROM system_settings WHERE setting_key='forwarding_policy'))=$3)`

func (h handler) load(ctx context.Context, id, owner string) (managed, error) {
	var m managed
	m.id = id
	var reauth, expired bool
	err := h.db.QueryRowContext(ctx, `SELECT u.kind,u.provider_kind,u.revision,u.allowed_base_urls,coalesce(u.header_name,''),coalesce(c.access_token,u.secret),
 coalesce(c.refresh_token,''),u.proxy_id,u.transport_kind,c.account_id,c.user_id,c.provider_data,coalesce(c.refresh_generation,0),coalesce(c.reauth_required,false) OR coalesce(c.refresh_state='uncertain',false), coalesce(c.access_token_expires_at<=`+h.now()+`,false)`+liveCredentials+`
 WHERE u.id=$1 AND ($2='' OR (u.kind='oauth' AND u.provider_kind=$2)) AND `+enabledCredentials, id, owner).Scan(&m.authKind, &m.kind, &m.revision, &m.scope, &m.header, &m.access, &m.refresh, &m.Proxy, &m.Transport, &m.account, &m.user, &m.raw, &m.generation, &reauth, &expired)
	if err != nil && err != sql.ErrNoRows {
		return m, errors.Join(errStorage, err)
	}
	if err == nil && (reauth || owner == "" && expired) {
		return m, errReauth
	}
	return m, err
}
func (h handler) actions(m *http.ServeMux) {
	for path, action := range map[string]string{
		"{provider}/{id}/refresh": "refresh",
		"{id}/quota/refresh":      "quota",
		"{id}/quota/reset":        "quota_reset",
	} {
		m.HandleFunc("POST /console/v1/routing/upstream-credentials/"+path, h.admin(func(w http.ResponseWriter, r *http.Request, p auth.Principal) {
			owner := r.PathValue("provider")
			var benefitID string
			if action == "quota_reset" {
				var in struct {
					Confirm   bool   `json:"confirm"`
					BenefitID string `json:"benefit_id"`
				}
				if !consolehttp.Read(w, r, consolehttp.BodyLimit, &in) {
					return
				}
				benefitID = in.BenefitID
				if !in.Confirm || benefitID == "" {
					consolehttp.Error(w, 422, "confirmation_required")
					return
				}
			}
			id, err := uuid.Parse(r.PathValue("id"))
			if err != nil {
				consolehttp.Error(w, 422, "invalid_id")
				return
			}
			result, err := h.execute(r.Context(), id, action, p.UserID, owner, benefitID, -1)
			switch {
			case errors.Is(err, errConflict) && action == "quota_reset":
				consolehttp.Error(w, 409, "benefit_unavailable")
			case errors.Is(err, errConflict):
				consolehttp.Error(w, 409, "conflict")
			case errors.Is(err, errUnsupported):
				consolehttp.Error(w, 422, "unsupported_operation")
			case errors.Is(err, errReauth):
				if owner == "" {
					owner = "credential"
				}
				consolehttp.Error(w, 422, owner+"_reauthentication_required")
			case errors.Is(err, sql.ErrNoRows):
				consolehttp.Error(w, 404, "not_found")
			case errors.Is(err, errStorage):
				consolehttp.Error(w, 500, "credential_persistence_failed")
			case err != nil:
				consolehttp.Error(w, 502, "credential_operation_failed")
			case result == nil:
				w.Header().Set("Cache-Control", "no-store")
				w.WriteHeader(204)
			default:
				consolehttp.Write(w, 200, result)
			}
		}))
	}
}
func (h handler) execute(ctx context.Context, id uuid.UUID, action, actor, owner, benefitID string, expected int64) (result any, err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, busy := operations.LoadOrStore(id, struct{}{}); busy {
		return nil, errConflict
	}
	defer operations.Delete(id)
	m, err := h.load(ctx, id.String(), owner)
	if err != nil {
		return nil, err
	}
	if expected >= 0 && m.generation != expected {
		return nil, nil
	}
	m.impl, _ = builtin.From(ctx).Lookup(m.kind)
	var purpose provider.Purpose
	var supported bool
	switch action {
	case "refresh":
		_, supported = m.impl.Provider().(provider.OAuth)
		purpose = provider.Refresh
	case "quota":
		_, supported = m.impl.Provider().(provider.QuotaReader)
		purpose = provider.Usage
	case "quota_reset":
		_, supported = m.impl.Provider().(provider.QuotaResetter)
		_, canRead := m.impl.Provider().(provider.QuotaReader)
		supported = supported && canRead
		purpose = provider.Reset
	}
	if !supported {
		return nil, errUnsupported
	}
	var scope []string
	if json.Unmarshal([]byte(m.scope), &scope) != nil {
		return nil, errConflict
	}
	var data provider.CredentialData
	if m.authKind == "oauth" {
		if !slices.Contains(scope, m.impl.Descriptor().DefaultBase) {
			return nil, errConflict
		}
		data, err = provider.ParseCredentialData(m.impl.Provider(), m.raw)
		if err != nil {
			return nil, err
		}
	} else {
		allowed := func(p provider.Purpose) bool {
			endpoint := m.impl.Target(p)
			return slices.ContainsFunc(scope, func(raw string) bool {
				base, e := target.NormalizeBase(raw)
				return e == nil && (endpoint == base || strings.HasPrefix(endpoint, base+"/"))
			})
		}
		if !allowed(purpose) || purpose == provider.Reset && !allowed(provider.Usage) || m.authKind == "header" && !target.ValidHeader(m.header) {
			return nil, errConflict
		}
	}
	settings, err := maintenance.Settings(ctx, h.db, m.kind)
	if err != nil {
		return nil, errors.Join(errStorage, err)
	}
	m.input = provider.Account{Credential: provider.Credential{ID: m.id, Kind: m.authKind, Header: m.header, Token: m.access, Data: data}, Settings: settings, Base: m.impl.Target(purpose)}
	var sender *maintenance.Sender
	if purpose != provider.Usage {
		sender, err = h.sender(ctx, m.impl, m.networkPolicy, purpose)
		if err != nil {
			return nil, err
		}
	}
	correlation := uuid.NewString()
	record := func(ctx context.Context, suffix string) error {
		if actor == "" && action == "quota" {
			return nil
		}
		operator := audit.System()
		if actor != "" {
			operator = audit.User(actor, "admin")
		}
		return audit.Insert(ctx, h.db, audit.Entry{
			Actor:  operator,
			Action: action + suffix, ObjectType: m.objectType(), ObjectID: m.id,
			CorrelationID: correlation,
		})
	}
	if err = record(ctx, "_requested"); err != nil {
		return nil, errors.Join(errStorage, err)
	}
	defer func() {
		if action == "quota_reset" && err == nil {
			return
		}
		suffix := "_completed"
		if err != nil {
			suffix = "_failed"
		}
		save, cancel := routing.CompletionContext(ctx, 5*time.Second)
		defer cancel()
		if record(save, suffix) != nil {
			slog.Warn("credential operation outcome audit failed", "correlation_id", correlation)
		}
	}()
	switch action {
	case "refresh":
		err = h.rotate(ctx, m, sender)
	case "quota":
		var needsReload bool
		needsReload, err = h.observeQuota(ctx, m, false)
		if actor == "" && !needsReload && ctx.Err() != nil {
			return nil, err
		}
	case "quota_reset":
		if actor == "" {
			return nil, errConflict
		}
		result, err = h.resetQuota(ctx, m, actor, correlation, benefitID, sender)
		if errors.Is(err, errConflict) {
			return nil, err
		}
	default:
		return nil, errConflict
	}
	if h.reload != nil {
		publish, cancel := routing.CompletionContext(ctx, 15*time.Second)
		defer cancel()
		if h.reload(publish) != nil {
			slog.Warn("credential snapshot reload failed", "correlation_id", correlation)
		}
	}
	return result, err
}
func (m managed) objectType() string {
	if m.authKind == "oauth" {
		return "oauth_credential"
	}
	return "upstream_credential"
}

func (h handler) resetQuota(ctx context.Context, m managed, actor, correlation, benefitID string, sender *maintenance.Sender) (any, error) {
	intent, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer intent.Rollback()
	err = quota.BeginReset(ctx, intent, h.sqlite, m.id, m.revision, actor, correlation, benefitID, time.Now())
	if errors.Is(err, quota.ErrInvalid) || errors.Is(err, quota.ErrStale) || errors.Is(err, quota.ErrGeneration) || errors.Is(err, sql.ErrNoRows) {
		return nil, errConflict
	}
	if err != nil {
		return nil, err
	}
	var current bool
	if err = intent.QueryRowContext(ctx, `SELECT `+currentNetwork, m.id, m.Proxy, sender.TransportKind()).Scan(&current); err != nil {
		return nil, err
	}
	if !current {
		return nil, errConflict
	}
	if err = intent.Commit(); err != nil {
		return nil, err
	}
	redeem, stop := routing.CompletionContext(ctx, 60*time.Second)
	defer stop()
	var out provider.ResetResult
	resetErr := ctx.Err()
	unsent := resetErr != nil
	if !unsent {
		attempt := &operationSender{RoundTripper: sender}
		out, resetErr = m.impl.Provider().(provider.QuotaResetter).Reset(redeem, attempt, m.input, benefitID, correlation)
		unsent = attempt.notSent(resetErr)
	}
	if resetErr != nil {
		out = provider.ResetResult{Outcome: "unknown"}
	}
	save, cancel := routing.CompletionContext(ctx, 15*time.Second)
	defer cancel()
	write, err := routing.BeginConditionalWrite(save, h.db, nil, errors.Is(resetErr, provider.ErrAccessInvalid))
	if err != nil {
		return nil, err
	}
	defer write.Rollback()
	save, tx := write.SQL, write.Tx
	err = quota.FinishReset(save, tx, h.sqlite, correlation, out, time.Now())
	if err != nil {
		return nil, err
	}
	if err = h.recordAccessFailure(save, tx, m, resetErr); err != nil {
		return nil, err
	}
	evidence := map[string]any{"benefit_id": benefitID, "outcome": out.Outcome, "windows_reset": out.Count, "redeem_request_id": correlation}
	if unsent {
		evidence["not_sent"] = true
	}
	after, _ := json.Marshal(evidence)
	err = audit.Insert(save, tx, audit.Entry{
		Actor:  audit.User(actor, "admin"),
		Action: "reset_quota", ObjectType: m.objectType(), ObjectID: m.id,
		CorrelationID: correlation,
		After:         string(after), Reason: "manual_reset_credit",
	})
	if err != nil {
		return nil, err
	}
	if err = commitObservation(save, write, resetErr); err != nil {
		return nil, err
	}
	refreshed := false
	if ctx.Err() == nil {
		_, readErr := h.observeQuota(ctx, m, true)
		refreshed = readErr == nil
	}
	return map[string]any{"outcome": out.Outcome, "windows_reset": out.Count, "correlation_id": correlation, "quota_refreshed": refreshed}, nil
}

func (h handler) recordAccessFailure(ctx context.Context, tx *sql.Tx, m managed, cause error) error {
	if m.authKind != "oauth" || !errors.Is(cause, provider.ErrAccessInvalid) {
		return nil
	}
	_, err := tx.ExecContext(ctx, `UPDATE oauth_credentials SET reauth_required=true,last_error_code='access_token_invalid',last_error_summary=NULL,updated_at=`+h.now()+`
 WHERE credential_id=$1 AND access_token=$2 AND refresh_generation=$3 AND refresh_state='idle' AND NOT reauth_required AND deleted_at IS NULL`, m.id, m.access, m.generation)
	return err
}

func (h handler) observeQuota(ctx context.Context, m managed, afterReset bool) (needsReload bool, err error) {
	at := time.Now()
	request, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var snapshot provider.QuotaSnapshot
	m.input.Base = m.impl.Target(provider.Usage)
	sender, fetchErr := h.sender(request, m.impl, m.networkPolicy, provider.Usage)
	if fetchErr == nil {
		snapshot, fetchErr = m.impl.Provider().(provider.QuotaReader).Usage(request, sender, m.input)
	}
	if fetchErr == nil {
		fetchErr = snapshot.Validate()
	}
	if fetchErr != nil && ctx.Err() != nil && !errors.Is(fetchErr, provider.ErrAccessInvalid) {
		return false, ctx.Err()
	}
	save, stop := routing.CompletionContext(ctx, 5*time.Second)
	defer stop()
	accessInvalid := errors.Is(fetchErr, provider.ErrAccessInvalid)
	if !afterReset && m.authKind == "oauth" && accessInvalid {
		routing.Writing(save)
	}
	write, err := routing.BeginConditionalWrite(save, h.db, nil, accessInvalid)
	if err != nil {
		return accessInvalid, err
	}
	defer write.Rollback()
	save, tx := write.SQL, write.Tx
	if fetchErr != nil {
		err = quota.Failure(save, tx, h.sqlite, m.id, m.revision, at, "quota_read_failed")
		if err == nil {
			err = h.recordAccessFailure(save, tx, m, fetchErr)
		}
	} else {
		err = quota.Apply(save, tx, h.sqlite, m.id, m.revision, snapshot, snapshot.ObservedAt.Add(20*time.Minute))
	}
	if err != nil {
		return accessInvalid, err
	}
	return true, errors.Join(fetchErr, commitObservation(save, write, fetchErr))
}

type operationSender struct {
	http.RoundTripper
	possiblySent atomic.Int32
}

func (s *operationSender) RoundTrip(req *http.Request) (*http.Response, error) {
	s.possiblySent.Add(1)
	resp, err := s.RoundTripper.RoundTrip(req)
	if resp == nil && transport.Classify(err) == transport.NotSent {
		s.possiblySent.Add(-1)
	}
	return resp, err
}

func (s *operationSender) notSent(err error) bool {
	return s.possiblySent.Load() == 0 && transport.Classify(err) == transport.NotSent
}

func (h handler) restoreUnsent(ctx context.Context, m managed) error {
	save, cancel := routing.CompletionContext(ctx, 15*time.Second)
	defer cancel()
	res, err := routing.ExecChange(save, h.db, h.sqlite, `UPDATE oauth_credentials SET refresh_state='idle',last_error_code='refresh_unavailable',updated_at=`+h.now()+` WHERE credential_id=$1 AND refresh_generation=$2 AND provider_kind=$3 AND deleted_at IS NULL AND refresh_state='uncertain' AND NOT reauth_required`, m.id, m.generation, m.kind)
	if err != nil {
		return err
	}
	if n, e := res.RowsAffected(); e != nil || n != 1 {
		return errConflict
	}
	return nil
}

func (h handler) rotate(ctx context.Context, m managed, sender *maintenance.Sender) error {
	routing.Writing(ctx)
	// A lost refresh reply must not cause the previous refresh token to be sent again.
	res, err := routing.ExecChange(ctx, h.db, h.sqlite, `UPDATE oauth_credentials SET refresh_state='uncertain',last_error_code='refresh_uncertain',last_error_summary=NULL,updated_at=`+h.now()+`
 WHERE credential_id=$1 AND `+currentNetwork+` AND refresh_generation=$4 AND provider_kind=$5 AND refresh_state='idle' AND NOT reauth_required AND deleted_at IS NULL`, m.id, m.Proxy, sender.TransportKind(), m.generation, m.kind)
	if errors.Is(err, routing.ErrPending) && res != nil {
		if n, e := res.RowsAffected(); e == nil && n == 1 {
			return errors.Join(err, h.restoreUnsent(ctx, m))
		}
	}
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errConflict
	}
	dispatch, stop := routing.CompletionContext(ctx, 60*time.Second)
	defer stop()
	if err := ctx.Err(); err != nil {
		return errors.Join(err, h.restoreUnsent(ctx, m))
	}
	attempt := &operationSender{RoundTripper: sender}
	tokens, err := m.impl.Provider().(provider.OAuth).Refresh(dispatch, attempt, m.refresh, m.input)
	save, cancel := routing.CompletionContext(ctx, 15*time.Second)
	defer cancel()
	if err != nil {
		if errors.Is(err, provider.ErrRefreshInvalid) {
			_, saveErr := routing.ExecChange(save, h.db, h.sqlite, `UPDATE oauth_credentials SET reauth_required=true,refresh_state='idle',last_error_code='refresh_token_invalid',updated_at=`+h.now()+` WHERE credential_id=$1 AND refresh_generation=$2 AND provider_kind=$3 AND deleted_at IS NULL AND refresh_state='uncertain' AND NOT reauth_required`, m.id, m.generation, m.kind)
			return errors.Join(err, saveErr)
		}
		if attempt.notSent(err) {
			// Only a definite pre-dispatch failure permits retrying the same token.
			return errors.Join(err, h.restoreUnsent(save, m))
		}
		return err
	}
	if changed(m.account, tokens.Identity.Account) || changed(m.user, tokens.Identity.User) {
		return errConflict
	}
	var expiry any
	if tokens.Expiry != nil {
		expiry = h.stamp(*tokens.Expiry)
	}

	if tokens.ProviderData != nil {
		if _, err = provider.ParseCredentialData(m.impl.Provider(), tokens.ProviderData); err != nil {
			return err
		}
	} else {
		tokens.ProviderData = m.raw
	}
	res, err = routing.ExecChange(save, h.db, h.sqlite, `UPDATE oauth_credentials SET id_token=coalesce($1,id_token),access_token=coalesce($2,access_token),refresh_token=coalesce($3,refresh_token),access_token_expires_at=CASE WHEN $4 THEN $5 ELSE access_token_expires_at END,last_refreshed_at=$6,updated_at=`+h.now()+`,refresh_generation=refresh_generation+1,reauth_required=false,last_error_code=NULL,last_error_summary=NULL,
 email=coalesce($7,email),account_id=coalesce($8,account_id),user_id=coalesce($9,user_id),plan_type=coalesce($10,plan_type),provider_data=$11,refresh_state='idle'
 WHERE credential_id=$12 AND refresh_generation=$13 AND provider_kind=$14 AND refresh_state='uncertain' AND NOT reauth_required AND deleted_at IS NULL`, tokens.ID, tokens.Access, tokens.Refresh, tokens.Access != nil, expiry, h.stamp(time.Now()), tokens.Identity.Email, tokens.Identity.Account, tokens.Identity.User, tokens.Identity.Plan, string(tokens.ProviderData), m.id, m.generation, m.kind)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return errConflict
	}
	return nil
}
func changed(before, after *string) bool { return before != nil && after != nil && *before != *after }
func Run(ctx context.Context, db *sql.DB, sqlite bool, socket string, reload func(context.Context) error) {
	h := handler{db: db, sqlite: sqlite, network: maintenance.Network{Socket: socket}, reload: reload}
	timer := time.NewTicker(time.Minute)
	defer timer.Stop()
	for ctx.Err() == nil {
		if err := h.tick(ctx, time.Now()); err != nil && ctx.Err() == nil {
			slog.Warn("credential maintenance incomplete")
		}
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
	}
}
func (h handler) tick(ctx context.Context, now time.Time) error {
	rows, err := h.db.QueryContext(ctx, `SELECT u.provider_kind,u.id,coalesce(c.refresh_generation,0),
 u.kind='oauth' AND CASE WHEN c.access_token_expires_at IS NULL THEN c.last_refreshed_at<=$1 ELSE c.access_token_expires_at<=$2 END,
 q.observed_at IS NULL OR q.observed_at<=$3 OR q.fresh_until<=$4 OR EXISTS (
 SELECT 1 FROM quota_reset_events e WHERE e.credential_id=u.id AND e.completed_at IS NOT NULL AND NOT e.reconciled)`+liveCredentials+`
 LEFT JOIN credential_quota_snapshots q ON q.credential_id=u.id AND q.credential_revision=u.revision AND q.schema_version=2
 WHERE `+enabledCredentials+` AND NOT coalesce(c.reauth_required,false) AND coalesce(c.refresh_state,'idle')='idle'`, h.stamp(now.Add(-8*24*time.Hour)), h.stamp(now.Add(5*time.Minute)), h.stamp(now.Add(-15*time.Minute)), h.stamp(now))
	if err != nil {
		return err
	}
	defer rows.Close()
	type item struct {
		kind           string
		id             uuid.UUID
		gen            int64
		refresh, quota bool
	}
	var due []item
	for rows.Next() {
		var x item
		if err = rows.Scan(&x.kind, &x.id, &x.gen, &x.refresh, &x.quota); err != nil {
			return err
		}
		impl, ok := builtin.From(ctx).Lookup(x.kind)
		if !ok {
			continue
		}
		_, read := impl.Provider().(provider.QuotaReader)
		x.quota = (x.refresh || x.quota) && read
		if x.refresh || x.quota {
			due = append(due, x)
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	var first error
	for _, x := range due {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if x.refresh {
			if _, err = h.execute(ctx, x.id, "refresh", "", x.kind, "", x.gen); err != nil {
				if first == nil {
					first = err
				}
				continue
			}
			x.gen++
		}
		if x.quota {
			if _, err = h.execute(ctx, x.id, "quota", "", "", "", x.gen); err != nil && first == nil {
				first = err
			}
		}
	}
	return first
}

func commitObservation(ctx context.Context, write *routing.WriteTx, cause error) error {
	if errors.Is(cause, provider.ErrAccessInvalid) {
		return routing.Commit(ctx, write)
	}
	return write.Tx.Commit()
}
