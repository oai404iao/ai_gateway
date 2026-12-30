package credentialwrite

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/provider/builtin"
	"github.com/oai404iao/ai_gateway/internal/transport"
)

const liveRows = ` FROM oauth_credentials c JOIN upstream_credentials u ON c.credential_id=u.id WHERE c.provider_kind=u.provider_kind AND u.kind='oauth' AND c.deleted_at IS NULL AND u.deleted_at IS NULL `

type settings struct {
	Label                         string  `json:"label"`
	Enabled                       bool    `json:"enabled"`
	Threshold                     int     `json:"quota_threshold_percent"`
	SessionIdentityMappingEnabled *bool   `json:"session_identity_mapping_enabled,omitempty"`
	Proxy                         *string `json:"proxy_id"`
	Transport                     *string `json:"transport_kind"`
}

func (s settings) valid() bool {
	return s.Label != "" && len(s.Label) <= 100 && strings.IndexFunc(s.Label, unicode.IsControl) < 0 && s.Threshold >= 1 && s.Threshold <= 100 &&
		(s.Proxy == nil || consolehttp.ValidID(*s.Proxy)) && (s.Transport == nil || transport.ValidKind(*s.Transport))
}

func (s settings) transportKind() string {
	if s.Transport == nil {
		return ""
	}
	return *s.Transport
}

type update struct {
	settings
	keepTransport bool
}

type target struct {
	ID    string    `json:"id"`
	Stamp time.Time `json:"updated_at"`
}

func (x mutation) change(r *http.Request, op string, raw []byte) ([]string, error) {
	var change *update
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
				Label                         string          `json:"label"`
				Enabled                       *bool           `json:"enabled"`
				Threshold                     int             `json:"quota_threshold_percent"`
				SessionIdentityMappingEnabled *bool           `json:"session_identity_mapping_enabled"`
				Proxy                         json.RawMessage `json:"proxy_id"`
				Transport                     json.RawMessage `json:"transport_kind"`
			}
			if !parse(raw, &in) || in.Enabled == nil {
				return nil, invalid
			}
			change = &update{keepTransport: in.Transport == nil}
			change.Label = strings.TrimSpace(in.Label)
			change.Enabled = *in.Enabled
			change.Threshold = in.Threshold
			change.SessionIdentityMappingEnabled = in.SessionIdentityMappingEnabled
			if !change.keepTransport && json.Unmarshal(in.Transport, &change.Transport) != nil {
				return nil, invalid
			}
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
		if !consolehttp.ValidID(t.ID) || t.Stamp.IsZero() || seen[t.ID] {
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

func (x mutation) apply(t target, op string, change *update) error {
	lock := " FOR UPDATE OF c,u"
	if x.sqlite {
		lock = ""
	}
	var before settings
	var beforeMapping bool
	var rev, kind string
	var stamp any
	if err := x.tx.QueryRowContext(x.ctx, `SELECT c.provider_kind,c.label,u.enabled,u.quota_threshold_percent,u.session_identity_mapping_enabled,u.proxy_id,u.transport_kind,u.revision,c.updated_at`+liveRows+` AND c.credential_id=$1`+lock, t.ID).Scan(&kind, &before.Label, &before.Enabled, &before.Threshold, &beforeMapping, &before.Proxy, &before.Transport, &rev, &stamp); err != nil {
		return err
	}
	before.SessionIdentityMappingEnabled = &beforeMapping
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
		if err := x.one(`UPDATE oauth_credentials SET refresh_state='idle',reauth_required=false,provider_data='{}',id_token='deleted',access_token='deleted',refresh_token='deleted',access_token_expires_at=NULL,last_error_code=NULL,last_error_summary=NULL,deleted_at=`+x.now+`,updated_at=`+x.now+` WHERE credential_id=$1 AND updated_at=$2 AND deleted_at IS NULL`, t.ID, stamp); err != nil {
			return err
		}
		if err := x.one(`UPDATE upstream_credentials SET enabled=false,proxy_id=NULL,revision=$1,deleted_at=`+x.now+`,updated_at=`+x.now+` WHERE id=$2 AND deleted_at IS NULL`, uuid.NewString(), t.ID); err != nil {
			return err
		}
		if _, err := x.tx.ExecContext(x.ctx, `DELETE FROM credential_identity_mappings WHERE credential_id=$1`, t.ID); err != nil {
			return err
		}
		return x.audit(t.ID, "delete", before, struct{}{})
	}
	next := before
	if change != nil {
		next = change.settings
		if change.keepTransport {
			next.Transport = before.Transport
		}
		if next.SessionIdentityMappingEnabled == nil {
			v := beforeMapping
			next.SessionIdentityMappingEnabled = &v
		}
	} else {
		next.Enabled = op == "enable"
	}
	nextMapping := beforeMapping
	if next.SessionIdentityMappingEnabled != nil {
		nextMapping = *next.SessionIdentityMappingEnabled
	}
	if _, ok := builtin.From(x.ctx).Lookup(kind); next.Enabled && !ok {
		return invalid
	}
	if err := x.one(`UPDATE oauth_credentials SET label=$1,updated_at=`+x.now+` WHERE credential_id=$2 AND updated_at=$3 AND deleted_at IS NULL`, next.Label, t.ID, stamp); err != nil {
		return err
	}
	proxyChanged := (before.Proxy == nil) != (next.Proxy == nil) || (before.Proxy != nil && *before.Proxy != *next.Proxy)
	if next.Enabled != before.Enabled || nextMapping != beforeMapping || proxyChanged {
		rev = uuid.NewString()
	}
	if err := x.one(`UPDATE upstream_credentials SET name=$1,enabled=$2,revision=$3,quota_threshold_percent=$4,session_identity_mapping_enabled=$5,proxy_id=$6,transport_kind=$7,updated_at=`+x.now+` WHERE id=$8 AND deleted_at IS NULL`, next.Label, next.Enabled, rev, next.Threshold, nextMapping, next.Proxy, next.Transport, t.ID); err != nil {
		return err
	}
	return x.audit(t.ID, "update", before, next)
}
