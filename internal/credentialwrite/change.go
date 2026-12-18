package credentialwrite

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
)

const liveRows = ` FROM codex_oauth_credentials c JOIN upstream_credentials u ON c.channel_id=u.id WHERE c.plugin_id='codex' AND u.connector_kind='codex' AND u.kind='codex_oauth' AND c.deleted_at IS NULL AND u.deleted_at IS NULL `
const statusPrefix = `CASE WHEN NOT $2 THEN 'disabled' `
const statusQuota = `WHEN quota_allowed=false OR quota_limit_reached THEN 'unavailable' WHEN primary_used_percent >= $3 OR secondary_used_percent >= $3 THEN 'draining' ELSE 'active' END`

type settings struct {
	Label     string  `json:"label"`
	Enabled   bool    `json:"enabled"`
	Threshold int     `json:"quota_threshold_percent"`
	Proxy     *string `json:"proxy_id"`
}

func (s settings) valid() bool {
	return s.Label != "" && len(s.Label) <= 100 && strings.IndexFunc(s.Label, unicode.IsControl) < 0 && s.Threshold >= 1 && s.Threshold <= 100 && (s.Proxy == nil || validID(*s.Proxy))
}

type target struct {
	ID    string    `json:"id"`
	Stamp time.Time `json:"updated_at"`
}

func (x mutation) change(r *http.Request, op string, raw []byte) ([]string, error) {
	var change *settings
	var items []target
	if op == "batch" {
		var in struct {
			Items     []target `json:"items"`
			Operation string   `json:"operation"`
		}
		if !parse(raw, &in) || len(in.Items) == 0 || len(in.Items) > 100 || (in.Operation != "disable" && in.Operation != "enable" && in.Operation != "delete") {
			return nil, invalid
		}
		op, items = in.Operation, in.Items
	} else {
		tag := r.Header.Get("If-Match")
		if len(r.Header.Values("If-Match")) != 1 || len(tag) < 3 || tag[0] != '"' || tag[len(tag)-1] != '"' {
			return nil, invalid
		}
		stamp, err := time.Parse(time.RFC3339Nano, tag[1:len(tag)-1])
		if err != nil {
			return nil, invalid
		}
		items = []target{{r.PathValue("id"), stamp}}
		if op == "update" {
			var in struct {
				Label     string          `json:"label"`
				Enabled   *bool           `json:"enabled"`
				Threshold int             `json:"quota_threshold_percent"`
				Proxy     json.RawMessage `json:"proxy_id"`
			}
			if !parse(raw, &in) || in.Enabled == nil {
				return nil, invalid
			}
			change = &settings{Label: strings.TrimSpace(in.Label), Enabled: *in.Enabled, Threshold: in.Threshold}
			if json.Unmarshal(in.Proxy, &change.Proxy) != nil || !change.valid() {
				return nil, invalid
			}
			if change.Proxy != nil {
				var ok bool
				if err := x.tx.QueryRowContext(x.ctx, `SELECT EXISTS(SELECT 1 FROM proxies WHERE id=$1 AND enabled)`, *change.Proxy).Scan(&ok); err != nil {
					return nil, err
				}
				if !ok {
					return nil, invalid
				}
			}
		}
	}
	seen := map[string]bool{}
	ids := make([]string, 0, len(items))
	for _, t := range items {
		if !validID(t.ID) || t.Stamp.IsZero() || seen[t.ID] {
			return nil, invalid
		}
		seen[t.ID] = true
		ids = append(ids, t.ID)
	}
	for _, t := range items {
		if err := x.apply(t, op, change); err != nil {
			return nil, err
		}
	}
	return ids, nil
}

func (x mutation) apply(t target, op string, change *settings) error {
	lock := " FOR UPDATE OF c,u"
	if x.sqlite {
		lock = ""
	}
	var before settings
	var rev string
	var stamp any
	if err := x.tx.QueryRowContext(x.ctx, `SELECT c.label,c.enabled,c.quota_threshold_percent,c.proxy_id,u.revision,c.updated_at`+liveRows+` AND c.channel_id=$1`+lock, t.ID).Scan(&before.Label, &before.Enabled, &before.Threshold, &before.Proxy, &rev, &stamp); err != nil {
		return err
	}
	ts, _ := stamp.(time.Time)
	if text, ok := stamp.(string); ok {
		ts, _ = time.Parse(time.RFC3339Nano, text)
	}
	if !t.Stamp.Equal(ts) {
		return conflict
	}
	if op == "delete" {
		var bound bool
		if err := x.tx.QueryRowContext(x.ctx, `SELECT EXISTS(SELECT 1 FROM upstream_channels WHERE credential_id=$1 AND deleted_at IS NULL)`, t.ID).Scan(&bound); err != nil {
			return err
		}
		if bound {
			return invalid
		}
		if err := x.one(`UPDATE codex_oauth_credentials SET enabled=false,runtime_status='disabled',reauth_required=false,id_token='deleted',access_token='deleted',refresh_token='deleted',access_token_expires_at=NULL,quota_allowed=NULL,quota_limit_reached=NULL,primary_used_percent=NULL,primary_window_seconds=NULL,primary_reset_at=NULL,secondary_used_percent=NULL,secondary_window_seconds=NULL,secondary_reset_at=NULL,quota_reset_credits_available=NULL,quota_checked_at=NULL,last_error_code=NULL,last_error_summary=NULL,proxy_id=NULL,deleted_at=`+x.now+`,updated_at=`+x.now+` WHERE channel_id=$1 AND updated_at=$2 AND deleted_at IS NULL`, t.ID, stamp); err != nil {
			return err
		}
		if err := x.one(`UPDATE upstream_credentials SET enabled=false,revision=$1,deleted_at=`+x.now+`,updated_at=`+x.now+` WHERE id=$2 AND deleted_at IS NULL`, uuid.NewString(), t.ID); err != nil {
			return err
		}
		return x.audit(t.ID, "delete", before, struct{}{})
	}
	next := before
	if change != nil {
		next = *change
	} else {
		next.Enabled = op == "enable"
	}
	if err := x.one(`UPDATE codex_oauth_credentials SET label=$1,enabled=$2,quota_threshold_percent=$3,proxy_id=$4,runtime_status=`+statusPrefix+`WHEN reauth_required THEN 'unavailable' `+statusQuota+`,updated_at=`+x.now+` WHERE channel_id=$5 AND updated_at=$6 AND deleted_at IS NULL`, next.Label, next.Enabled, next.Threshold, next.Proxy, t.ID, stamp); err != nil {
		return err
	}
	if next.Enabled != before.Enabled {
		rev = uuid.NewString()
	}
	if err := x.one(`UPDATE upstream_credentials SET name=$1,enabled=$2,revision=$3,updated_at=`+x.now+` WHERE id=$4 AND deleted_at IS NULL`, next.Label, next.Enabled, rev, t.ID); err != nil {
		return err
	}
	return x.audit(t.ID, "update", before, next)
}
