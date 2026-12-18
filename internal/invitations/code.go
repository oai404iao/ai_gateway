package invitations

import (
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/auth"
)

func (s *service) code(r *http.Request, p auth.Principal) (object, error) {
	var in struct {
		Name    string     `json:"name"`
		Code    *string    `json:"invitation_code"`
		Max     *int64     `json:"max_uses"`
		Expiry  *time.Time `json:"expires_at"`
		Enabled *bool      `json:"enabled"`
		Group   string     `json:"user_group_id"`
		Balance string     `json:"initial_balance_amount"`
	}
	if err := decode(r, &in); err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.Name) == "" || len(in.Name) > 100 || in.Max != nil && *in.Max <= 0 {
		return nil, invalid
	}
	in.Name = strings.TrimSpace(in.Name)
	initial, err := balance(in.Balance)
	if err != nil {
		return nil, err
	}
	enabled := in.Enabled == nil || *in.Enabled
	var expiry any
	if in.Expiry != nil {
		expiry = s.stamp(*in.Expiry)
	}
	ctx := r.Context()
	tx, err := s.begin(ctx, p)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err = checkGroup(ctx, tx, in.Group); err != nil {
		return nil, err
	}
	id := r.PathValue("id")
	corr := uuid.NewString()
	out := object{"correlation_id": corr}
	action := "create"
	before := object{}
	var used int64
	if id == "" {
		if in.Code == nil {
			return nil, invalid
		}
		raw := strings.TrimSpace(*in.Code)
		if !validCode(raw) {
			return nil, invalid
		}
		id = uuid.NewString()
		out["invitation_code"] = raw
		err = tx.QueryRowContext(ctx, `INSERT INTO registration_invitation_codes(id,name,code_hash,max_uses,expires_at,enabled,user_group_id,initial_balance_amount,created_by) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9) ON CONFLICT DO NOTHING RETURNING id`, id, in.Name, digest(raw), in.Max, expiry, enabled, in.Group, initial, p.UserID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, codeConflict
		}
	} else {
		action = "update"
		if in.Enabled == nil || in.Code != nil {
			return nil, invalid
		}
		tag := r.Header.Get("If-Match")
		if len(tag) < 3 || tag[0] != '"' || !strings.HasSuffix(tag, `Z"`) {
			return nil, invalid
		}
		expected, e := time.Parse(time.RFC3339Nano, tag[1:len(tag)-1])
		if e != nil {
			return nil, invalid
		}
		var name, updated, group, oldBalance string
		var oldMax *int64
		var oldExpiry *string
		var active bool
		err = tx.QueryRowContext(ctx, `SELECT name,used_count,max_uses,expires_at,enabled,user_group_id,CAST(initial_balance_amount AS TEXT),updated_at FROM registration_invitation_codes WHERE id=$1`, id).Scan(&name, &used, &oldMax, &oldExpiry, &active, &group, &oldBalance, &updated)
		if err != nil {
			return nil, err
		}
		actual, e := time.Parse(time.RFC3339Nano, updated)
		if e != nil {
			return nil, e
		}
		if !actual.Equal(expected) {
			return nil, conflict
		}
		if in.Max != nil && *in.Max < used {
			return nil, invalid
		}
		before = object{"name": name, "used_count": used, "max_uses": oldMax, "expires_at": oldExpiry, "enabled": active, "user_group_id": group, "initial_balance_amount": oldBalance, "updated_at": updated}
		err = tx.QueryRowContext(ctx, `UPDATE registration_invitation_codes SET name=$1,max_uses=$2,expires_at=$3,enabled=$4,user_group_id=$5,initial_balance_amount=$6,updated_at=`+s.now+` WHERE id=$7 AND updated_at=$8 RETURNING id`, in.Name, in.Max, expiry, enabled, in.Group, initial, id, s.stamp(expected)).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, conflict
		}
		if err != nil && strings.Contains(strings.ToLower(err.Error()), "unique constraint") {
			return nil, codeConflict
		}
	}
	if err != nil {
		return nil, err
	}
	out["id"] = id
	after := object{"id": id, "name": in.Name, "used_count": used, "max_uses": in.Max, "expires_at": expiry, "enabled": enabled, "user_group_id": in.Group, "initial_balance_amount": initial}
	if err = audit(ctx, tx, p, action, "registration_invitation_code", id, corr, before, after); err != nil {
		return nil, err
	}
	return out, tx.Commit()
}
