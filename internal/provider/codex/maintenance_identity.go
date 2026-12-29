package codex

import (
	"cmp"
	"encoding/base64"
	jsonv2 "encoding/json/v2"
	"strings"
	"time"
	"unicode"

	"github.com/oai404iao/ai_gateway/internal/provider"
)

// Claims are metadata, not authentication. Import verifies access through model discovery.
func decodeClaims(token string, out any) error {
	parts := strings.SplitN(token, ".", 4)
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return errMaintenance
	}
	enc := base64.RawURLEncoding.Strict()
	if strings.HasSuffix(parts[1], "=") {
		enc = base64.URLEncoding.Strict()
	}
	b, err := enc.DecodeString(parts[1])
	if err != nil || strings.TrimSpace(string(b)) == "null" || jsonv2.Unmarshal(b, out) != nil {
		return errMaintenance
	}
	return nil
}

type claims struct {
	provider.Identity
	Fedramp bool
}

func identityClaims(token string) (claims, error) {
	var c struct {
		Email   *string `json:"email"`
		Sub     *string `json:"sub"`
		Profile struct {
			Email *string `json:"email"`
		} `json:"https://api.openai.com/profile"`
		Auth struct {
			Plan    *string         `json:"chatgpt_plan_type"`
			Account *string         `json:"chatgpt_account_id"`
			User    *string         `json:"chatgpt_user_id"`
			Alias   *string         `json:"user_id"`
			Fedramp defaulted[bool] `json:"chatgpt_account_is_fedramp"`
		} `json:"https://api.openai.com/auth"`
	}
	if err := decodeClaims(token, &c); err != nil {
		return claims{}, err
	}
	id := claims{Identity: provider.Identity{Email: cmp.Or(c.Email, c.Profile.Email), Account: c.Auth.Account, User: cmp.Or(c.Auth.User, c.Auth.Alias, c.Sub), Plan: c.Auth.Plan}, Fedramp: c.Auth.Fedramp.value}
	for _, field := range []struct {
		value **string
		limit int
	}{{&id.Email, 320}, {&id.Account, 300}, {&id.User, 300}, {&id.Plan, 100}} {
		if v := *field.value; v != nil {
			s := strings.TrimSpace(*v)
			if len(s) > field.limit || strings.IndexFunc(s, unicode.IsControl) >= 0 {
				return claims{}, errMaintenance
			}
			*v = s
			if s == "" {
				*field.value = nil
			}
		}
	}
	return id, nil
}
func expiration(token string) (*time.Time, error) {
	var c struct {
		Exp *int64 `json:"exp"`
	}
	if err := decodeClaims(token, &c); err != nil || c.Exp == nil {
		return nil, err
	}
	t := time.Unix(*c.Exp, 0).UTC()
	if t.Year() < 1 || t.Year() > 9999 {
		return nil, errMaintenance
	}
	return &t, nil
}
