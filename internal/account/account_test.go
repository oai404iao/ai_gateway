package account_test

import (
	"crypto/ed25519"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/account"
	"github.com/oai404iao/ai_gateway/internal/auth"
	"github.com/oai404iao/ai_gateway/internal/store"
)

const owner = "10000000-0000-4000-8000-000000000001"
const other = "10000000-0000-4000-8000-000000000002"
const first = "20000000-0000-4000-8000-000000000001"
const second = "20000000-0000-4000-8000-000000000002"
const hidden = "20000000-0000-4000-8000-000000000003"
const restricted = "20000000-0000-4000-8000-000000000004"
const stamp = "2025-02-03T15:06:01.000000Z"

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

type client struct {
	db    *sql.DB
	mux   *http.ServeMux
	token string
}

func setup(t *testing.T, role string) client {
	t.Helper()
	data := t.TempDir()
	check(t, os.Chmod(data, 0700))
	db, err := store.Open(t.Context(), "sqlite://"+filepath.Join(data, "gateway.sqlite"))
	check(t, err)
	t.Cleanup(func() { db.Close() })
	sid := uuid.NewString()
	_, err = db.Exec(`INSERT INTO users(id,display_name,role) VALUES($1,'Owner',$2),($3,'Other','user')`, owner, role, other)
	check(t, err)
	_, err = db.Exec(`INSERT INTO user_sessions(id,user_id,refresh_token_hash,expires_at,purpose) VALUES($1,$2,zeroblob(32),'2099-01-01T00:00:00.000000Z','normal')`, sid, owner)
	check(t, err)
	pub, key, err := ed25519.GenerateKey(nil)
	check(t, err)
	private, err := x509.MarshalPKCS8PrivateKey(key)
	check(t, err)
	public, err := x509.MarshalPKIXPublicKey(pub)
	check(t, err)
	d := t.TempDir()
	cfg := auth.Config{Issuer: "issuer", Audience: "console", KeyID: "key", SigningKeyPath: filepath.Join(d, "private.pem"), VerificationKeyPath: filepath.Join(d, "public.pem"), AccessTokenTTLSeconds: 900, RefreshTokenTTLSeconds: 3600}
	check(t, os.WriteFile(cfg.SigningKeyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}), 0600))
	check(t, os.WriteFile(cfg.VerificationKeyPath, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: public}), 0600))
	svc, err := auth.New(db, true, cfg)
	check(t, err)
	mux := http.NewServeMux()
	account.Register(mux, db, true, svc)
	token := jwt.NewWithClaims(jwt.SigningMethodEdDSA, jwt.MapClaims{"iss": "issuer", "aud": "console", "sub": owner, "sid": sid, "iat": time.Now().Unix(), "exp": time.Now().Add(time.Minute).Unix(), "role": role, "auth_version": 1, "session_purpose": "normal", "jti": uuid.NewString()})
	token.Header["kid"] = "key"
	bearer, err := token.SignedString(key)
	check(t, err)
	return client{db, mux, bearer}
}

func (c client) get(t *testing.T, path string, status int) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("GET", "/console/v1/"+path, nil)
	req.Header.Set("Authorization", "Bearer "+c.token)
	w := httptest.NewRecorder()
	c.mux.ServeHTTP(w, req)
	if w.Code != status || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%s: status %d want %d", path, w.Code, status)
	}
	return w
}
func (c client) exec(t *testing.T, q string, args ...any) {
	t.Helper()
	_, err := c.db.Exec(q, args...)
	check(t, err)
}

func TestOwnKeys(t *testing.T) {
	c := setup(t, "admin")
	for _, id := range []string{first, second, hidden, restricted} {
		uid := owner
		if id == hidden {
			uid = other
		}
		c.exec(t, `INSERT INTO api_keys(id,user_id,name,secret_value,status,permissions,allowed_group_ids,allowed_channel_ids,quota_used_amount,created_at,updated_at,is_system) VALUES($1,$2,'A%B'||$1,$3,'active','["proxy"]','[]','[]','1.23',$4,$4,$5)`, id, uid, "secret-"+id, stamp, id == restricted)
	}
	page := c.get(t, "me/api-keys?limit=1&q=%25", 200)
	var result struct {
		Total int
		Next  string `json:"next_cursor"`
		Items []struct {
			ID          string
			Permissions []string
			Amount      string `json:"quota_used_amount"`
		}
	}
	check(t, json.Unmarshal(page.Body.Bytes(), &result))
	if result.Total != 2 || len(result.Items) != 1 || result.Items[0].ID != second || result.Items[0].Amount != "1.23000000" || len(result.Items[0].Permissions) != 1 || result.Next == "" {
		t.Fatal("wrong scoped first page")
	}
	next := c.get(t, "me/api-keys?q=%25&cursor="+result.Next, 200)
	if !strings.Contains(next.Body.String(), "secret-"+first) || strings.Contains(next.Body.String(), second) {
		t.Fatal("wrong second page")
	}
	c.get(t, "me/api-keys?cursor="+result.Next, 422)
	c.get(t, "me/api-keys?user_id="+other, 400)
	c.get(t, "me/api-keys/"+hidden, 404)
	c.get(t, "me/api-keys/"+restricted, 404)
	if c.get(t, "me/api-keys/"+first, 200).Header().Get("ETag") != `"`+stamp+`"` {
		t.Fatal("missing etag")
	}
}

func logClient(t *testing.T) client {
	t.Helper()
	c := setup(t, "admin")
	c.exec(t, `INSERT INTO api_keys(id,user_id,name,secret_value,status,permissions) SELECT id,id,'Test','key-'||id,'active','["proxy"]' FROM users WHERE id IN ($1,$2)`, owner, other)
	c.exec(t, `INSERT INTO models(id,source_model_id,display_name,price_unit_tokens,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,price_effective_at)
 VALUES(ag_md5_uuid('model'),'m','Model',1,'0.5','0','0','0',ag_now())`)
	return c
}

func (c client) fact(t *testing.T, id, user, source, when string) {
	t.Helper()
	c.exec(t, `INSERT INTO request_metering_facts(id,user_id,api_key_id,request_source,started_at,completed_at,api_format,api_operation,request_protocol,client_model,outcome,peak_pricing,cost_amount,model_id,currency,price_unit_tokens,price_effective_at,input_unit_price,cached_input_unit_price,cache_write_unit_price,output_unit_price,input_tokens,output_tokens)
 VALUES($1,$2,$2,$3,$4,$4,'open_ai_responses','responses','non_stream','m','succeeded',1,'0.5',ag_md5_uuid('model'),'USD',1,$4,'0.5','0','0','0',1,0)`, id, user, source, when)
}

func TestSelfLogs(t *testing.T) {
	c := logClient(t)
	channel := uuid.NewString()
	c.exec(t, `INSERT INTO channel_identity_registry(id,label) VALUES($1,'private-channel')`, channel)
	for id, uid := range map[string]string{first: owner, second: other} {
		c.exec(t, `INSERT INTO request_logs(id,user_id,api_key_id,channel_id,started_at,completed_at,api_format,client_model,cost_amount,peak_pricing,api_operation,outcome) VALUES($1,$2,$2,$3,$4,$4,'open_ai_responses','m','0.5',1,'responses','succeeded')`, id, uid, channel, stamp)
	}
	c.fact(t, first, owner, "client", stamp)
	c.exec(t, `INSERT INTO request_settlements(request_id,settled_at,cost_amount,currency) VALUES($1,$2,'0.5','USD')`, first, stamp)
	for _, path := range []string{"me/request-logs?model=m&billed=true&outcome=succeeded", "me/request-logs/" + first} {
		s := c.get(t, path, 200).Body.String()
		if strings.Contains(s, channel) || strings.Contains(s, "private-channel") || strings.Contains(s, other) || !strings.Contains(s, `"channel_id":null`) || !strings.Contains(s, `"cost_amount":"0.50000000"`) || !strings.Contains(s, `"peak_pricing":true`) {
			t.Fatal("log scope or fields incorrect")
		}
	}
	c.get(t, "me/request-logs?user_id="+other, 400)
	c.get(t, "me/request-logs/"+second, 404)
	c.get(t, "me/request-logs?api_operation=invalid", 422)
}

func TestCalendar(t *testing.T) {
	c := logClient(t)
	now := time.Now().UTC()
	for _, day := range []int{-365, -4, -1, 0} {
		when := now.AddDate(0, 0, day).Format("2006-01-02T15:04:05.000000Z")
		c.fact(t, uuid.NewString(), owner, "client", when)
		c.fact(t, uuid.NewString(), other, "client", when)
		c.fact(t, uuid.NewString(), owner, "scheduled_test", when)
	}
	var report struct {
		Days   []any
		Total  int `json:"total_request_count"`
		Streak int `json:"current_streak_days"`
	}
	check(t, json.Unmarshal(c.get(t, "me/usage", 200).Body.Bytes(), &report))
	if len(report.Days) != 365 || report.Total != 3 || report.Streak != 2 {
		t.Fatal("calendar must use only client facts within UTC year")
	}
}

func TestSessionScope(t *testing.T) {
	c := setup(t, "user")
	if body := c.get(t, "me/sessions", 200).Body.String(); !strings.Contains(body, `"is_current":true`) {
		t.Fatalf("expected current session, got %s", body)
	}
	c.exec(t, `UPDATE user_sessions SET revoked_at=$1`, stamp)
	c.get(t, "me/usage", 401)
}
func TestInvitationScope(t *testing.T) {
	c := setup(t, "user")
	c.get(t, "registration-invitation-codes", 403)
	c.get(t, "registration-invitation-codes/"+first, 403)
	a := setup(t, "admin")
	a.exec(t, `INSERT INTO registration_invitation_codes(id,code_hash,name,enabled,initial_balance_amount,updated_at,user_group_id,created_by) SELECT $1,CAST('forbidden-hash' AS BLOB),'welcome',1,'0',$2,user_group_id,id FROM users WHERE id=$3`, first, stamp, owner)
	for _, path := range []string{"registration-invitation-codes", "registration-invitation-codes/" + first} {
		s := a.get(t, path, 200).Body.String()
		if strings.Contains(s, "forbidden-hash") || !strings.Contains(s, "welcome") {
			t.Fatal("invitation projection incorrect")
		}
	}
}
