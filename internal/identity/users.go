package identity

import (
	"encoding/json"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/oai404iao/ai_gateway/internal/consolehttp"
)

const defaultUser = "00000000-0000-0000-0000-000000000101"
const defaultAdmin = "00000000-0000-0000-0000-000000000102"

var money = regexp.MustCompile(`^-?(0|[1-9][0-9]{0,15})(\.[0-9]{1,8})?$`)

type adjustment struct {
	Operation string `json:"operation"`
	Amount    string `json:"amount"`
}

type changes struct {
	Status  *string         `json:"status"`
	Balance *adjustment     `json:"balance"`
	Group   *string         `json:"user_group_id"`
	Policy  json.RawMessage `json:"default_api_key_policy_id"`
}

type patch struct {
	Name   *string         `json:"display_name"`
	Email  json.RawMessage `json:"email"`
	Role   *string         `json:"role"`
	Amount *string         `json:"balance_amount"`
	Status *string         `json:"status"`
	Group  *string         `json:"user_group_id"`
	Policy json.RawMessage `json:"default_api_key_policy_id"`
}

func (x *mutation) batch(b []byte) ([]string, error) {
	var in struct {
		Items []struct {
			ID string    `json:"id"`
			At time.Time `json:"updated_at"`
		} `json:"items"`
		Changes changes `json:"changes"`
	}
	if !consolehttp.Decode(b, &in) || len(in.Items) < 1 || len(in.Items) > 100 {
		return nil, invalid
	}
	c := in.Changes
	if c.Status == nil && c.Balance == nil && c.Group == nil && c.Policy == nil || c.Balance != nil && strings.HasPrefix(c.Balance.Amount, "-") {
		return nil, invalid
	}
	ids := []string{}
	for _, item := range in.Items {
		if !consolehttp.ValidID(item.ID) || item.At.IsZero() || slices.Contains(ids, item.ID) {
			return nil, invalid
		}
		if e := x.change(item.ID, "batch_update", item.At, nil, &c); e != nil {
			return nil, e
		}
		ids = append(ids, item.ID)
	}
	return ids, nil
}

func adjust(current string, a adjustment) (string, error) {
	if !money.MatchString(a.Amount) {
		return "", invalid
	}
	prev, ok := new(big.Rat).SetString(current)
	if !ok {
		return "", invalid
	}
	v, _ := new(big.Rat).SetString(a.Amount)
	switch a.Operation {
	case "increase":
		v.Add(prev, v)
	case "decrease":
		v.Sub(prev, v)
	case "set":
	default:
		return "", invalid
	}
	out := strings.TrimSuffix(strings.TrimRight(v.FloatString(8), "0"), ".")
	if !money.MatchString(out) {
		return "", invalid
	}
	return out, nil
}

func (x *mutation) revoke(id string) error {
	return x.run(`UPDATE user_sessions SET revoked_at=`+x.now+` WHERE user_id=$1 AND revoked_at IS NULL`, id)
}

func (x *mutation) user(id, action string, b []byte, batch *changes) error {
	if action == "delete" {
		if id == x.actor {
			return conflict
		}
		if err := x.run(`UPDATE users SET email=NULL,display_name=$1,role='user',status='disabled',password_hash=NULL,password_change_required=false,temporary_password_issued_at=NULL,temporary_password_expires_at=NULL,auth_version=auth_version+1,user_group_id=$2,default_api_key_policy_id=NULL,deleted_at=`+x.now+`,deleted_by=$3,updated_at=`+x.now+` WHERE id=$4`, "Deleted user "+strings.ReplaceAll(id, "-", ""), defaultUser, x.actor, id); err != nil {
			return err
		}
		if err := x.revoke(id); err != nil {
			return err
		}
		if err := x.run(`UPDATE user_invitations SET revoked_at=`+x.now+` WHERE user_id=$1 AND accepted_at IS NULL AND revoked_at IS NULL`, id); err != nil {
			return err
		}
		return x.eraseKeys("user_id", id)
	}
	var p patch
	var adj *adjustment
	if batch == nil {
		if !consolehttp.Decode(b, &p) || p.Name == nil && p.Email == nil && p.Role == nil && p.Amount == nil && p.Status == nil && p.Group == nil && p.Policy == nil {
			return invalid
		}
		if p.Amount != nil {
			adj = &adjustment{"set", *p.Amount}
		}
	} else {
		p.Status, p.Group, p.Policy, adj = batch.Status, batch.Group, batch.Policy, batch.Balance
	}
	var name, role, status, balance, group string
	var email, policy, systemRole *string
	var noPassword bool
	if e := x.tx.QueryRowContext(x.ctx, `SELECT u.display_name,u.role,u.status,CAST(u.balance_amount AS TEXT),u.user_group_id,u.email,u.default_api_key_policy_id,g.system_role,(u.password_hash IS NULL) FROM users u JOIN user_groups g ON u.user_group_id=g.id WHERE u.id=$1`, id).Scan(&name, &role, &status, &balance, &group, &email, &policy, &systemRole, &noPassword); e != nil {
		return e
	}
	revoke := false
	if p.Name != nil {
		name = strings.TrimSpace(*p.Name)
		if name == "" || len(name) > 200 || strings.ContainsRune(name, 0) {
			return invalid
		}
	}
	if p.Status != nil {
		states := []string{"active", "suspended", "disabled"}
		if !slices.Contains(states, status) || !slices.Contains(states, *p.Status) || *p.Status == "active" && status != "active" && noPassword && email != nil {
			return invalid
		}
		if id == x.actor && *p.Status != "active" {
			return conflict
		}
		revoke = status != *p.Status
		status = *p.Status
	}
	if p.Email != nil {
		var next *string
		if json.Unmarshal(p.Email, &next) != nil {
			return invalid
		}
		if next != nil && (!strings.Contains(*next, "@") || strings.ContainsAny(*next, " \t\r\n\x00") || len(*next) > 320) {
			return invalid
		}
		if id == x.actor && next == nil {
			return conflict
		}
		changed := (email == nil) != (next == nil) || next != nil && email != nil && *email != *next
		if changed && noPassword {
			return invalid
		}
		revoke = revoke || changed
		email = next
	}
	if p.Role != nil && *p.Role != role {
		if id == x.actor {
			return conflict
		}
		if *p.Role != "admin" && *p.Role != "user" {
			return invalid
		}
		if systemRole != nil && *systemRole == role {
			group = defaultUser
			if *p.Role == "admin" {
				group = defaultAdmin
			}
		}
		revoke = true
		role = *p.Role
	}
	if p.Group != nil {
		if !consolehttp.ValidID(*p.Group) {
			return invalid
		}
		if err := x.require(invalid, `SELECT 1 FROM user_groups WHERE id=$1 AND deleted_at IS NULL`, *p.Group); err != nil {
			return err
		}
		group = *p.Group
	}
	if p.Policy != nil {
		var next *string
		if json.Unmarshal(p.Policy, &next) != nil || next != nil && !consolehttp.ValidID(*next) {
			return invalid
		}
		if next != nil && (policy == nil || *next != *policy) {
			if err := x.require(invalid, `SELECT 1 FROM api_key_policies WHERE id=$1 AND enabled`, *next); err != nil {
				return err
			}
		}
		policy = next
	}
	if adj != nil {
		var err error
		balance, err = adjust(balance, *adj)
		if err != nil {
			return err
		}
	}
	amount := "$5::text::numeric"
	if x.sqlite {
		amount = "$5"
	}
	if e := x.run(`UPDATE users SET display_name=$1,email=$2,role=$3,status=$4,balance_amount=`+amount+`,user_group_id=$6,default_api_key_policy_id=$7,auth_version=auth_version+CASE WHEN $8 THEN 1 ELSE 0 END,updated_at=`+x.now+` WHERE id=$9`, name, email, role, status, balance, group, policy, revoke, id); e != nil {
		return e
	}
	if revoke {
		return x.revoke(id)
	}
	return nil
}
