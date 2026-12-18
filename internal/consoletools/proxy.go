package consoletools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/proxy"
)

const (
	lookupHost  = "ip-api.com"
	lookupURL   = "http://" + lookupHost + "/json/"
	fields      = "status,message,continent,continentCode,country,countryCode,region,regionName,city,district,zip,lat,lon,timezone,offset,currency,isp,org,as,asname,mobile,proxy,hosting,query"
	maxBody     = 64 << 10
	badConfig   = "proxy_test_invalid_configuration"
	unavailable = "proxy_test_unavailable"
	limited     = "proxy_test_rate_limited"
)

type draft struct {
	ID       *string         `json:"proxy_id"`
	URL      string          `json:"proxy_url"`
	Username json.RawMessage `json:"username"`
	Password json.RawMessage `json:"password"`
}

func parseDraft(w http.ResponseWriter, r *http.Request) (draft, bool) {
	var v draft
	typ, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || typ != "application/json" || len(r.Header.Values("Content-Type")) != 1 || r.Header.Get("Content-Encoding") != "" {
		return v, false
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 262144))
	if err != nil || !utf8.Valid(b) || !json.Valid(b) {
		return v, false
	}
	d := json.NewDecoder(bytes.NewReader(b))
	tok, err := d.Token()
	if err != nil || tok != json.Delim('{') {
		return v, false
	}
	seen := map[string]bool{}
	for d.More() {
		k, err := d.Token()
		s, ok := k.(string)
		if err != nil || !ok || s != strings.ToLower(s) || seen[s] || d.Decode(new(json.RawMessage)) != nil {
			return v, false
		}
		seen[s] = true
	}
	d = json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(&v) != nil {
		return v, false
	}
	if v.ID != nil && uuid.Validate(*v.ID) != nil {
		return v, false
	}
	return v, true
}

func (s *server) resolve(w http.ResponseWriter, r *http.Request, d draft) *url.URL {
	u := proxy.Endpoint(d.URL)
	if u == nil {
		fail(w, 422, badConfig)
		return nil
	}
	var user, pass *string
	if d.ID != nil {
		var saved string
		err := s.db.QueryRowContext(r.Context(), `SELECT proxy_url,username,password FROM proxies WHERE id=$1`, *d.ID).Scan(&saved, &user, &pass)
		if errors.Is(err, sql.ErrNoRows) {
			fail(w, 404, "not found")
			return nil
		}
		if err != nil {
			fail(w, 500, "lookup failed")
			return nil
		}
		old := proxy.Endpoint(saved)
		if old == nil || old.Host != u.Host || old.Scheme != u.Scheme {
			if d.Username == nil && user != nil || d.Password == nil && pass != nil {
				fail(w, 422, "proxy_test_credentials_required")
				return nil
			}
			user, pass = nil, nil
		}
	}
	if d.Username != nil && json.Unmarshal(d.Username, &user) != nil || d.Password != nil && json.Unmarshal(d.Password, &pass) != nil {
		fail(w, 422, badConfig)
		return nil
	}
	if proxy.WithCredentials(u, user, pass) == nil {
		fail(w, 422, badConfig)
		return nil
	}
	return u
}

type timeouts struct {
	Connect int `json:"connect_timeout_seconds"`
	Head    int `json:"response_header_timeout_seconds"`
	Idle    int `json:"stream_idle_timeout_seconds"`
}

func (s *server) timeouts(ctx context.Context) (timeouts, error) {
	v := struct {
		Upstream timeouts `json:"upstream"`
	}{timeouts{10, 30, 90}}
	var raw []byte
	err := s.db.QueryRowContext(ctx, `SELECT value FROM system_settings WHERE setting_key='forwarding_policy'`).Scan(&raw)
	if err == nil {
		err = json.Unmarshal(raw, &v)
	} else if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	t := v.Upstream
	if t.Connect <= 0 || t.Head <= t.Connect || t.Idle <= 0 || t.Head > 86400 || t.Idle > 86400 {
		return t, errors.New("invalid timeouts")
	}
	return t, err
}

func (s *server) cooldown(key [32]byte, record bool, ttl *uint64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for k, t := range s.cooldowns {
		if !t.After(now) {
			delete(s.cooldowns, k)
		}
	}
	if record {
		seconds := uint64(60)
		if ttl != nil {
			seconds = max(1, min(*ttl, 86400))
		}
		s.cooldowns[key] = now.Add(time.Duration(seconds) * time.Second)
	}
	_, ok := s.cooldowns[key]
	return ok
}

func number(h http.Header, name string, bits int) *uint64 {
	v, err := strconv.ParseUint(h.Get(name), 10, bits)
	if err != nil {
		return nil
	}
	return &v
}

func (s *server) proxyTest(w http.ResponseWriter, r *http.Request) {
	d, ok := parseDraft(w, r)
	if !ok {
		fail(w, 422, badConfig)
		return
	}
	u := s.resolve(w, r, d)
	if u == nil {
		return
	}
	key := sha256.Sum256([]byte(u.String()))
	if s.cooldown(key, false, nil) {
		fail(w, 429, limited)
		return
	}
	t, err := s.timeouts(r.Context())
	if err != nil {
		fail(w, 500, "lookup failed")
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", lookupURL+"?fields="+url.QueryEscape(fields)+"&lang=en", nil)
	if err != nil {
		fail(w, 500, unavailable)
		return
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "ai-gateway/0.15.3")
	started := time.Now()
	timer := time.AfterFunc(time.Duration(t.Head)*time.Second, cancel)
	defer timer.Stop()
	tr := &http.Transport{DisableKeepAlives: true, DisableCompression: true, TLSHandshakeTimeout: time.Duration(t.Connect) * time.Second}
	proxy.Configure(tr, u, time.Duration(t.Connect)*time.Second)
	defer tr.CloseIdleConnections()
	client := http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		var ne net.Error
		if ctx.Err() != nil || errors.As(err, &ne) && ne.Timeout() {
			fail(w, 504, "proxy_test_timeout")
		} else {
			fail(w, 502, unavailable)
		}
		return
	}
	defer resp.Body.Close()
	timer.Reset(time.Duration(t.Idle) * time.Second)
	left, ttl := number(resp.Header, "X-RL", 32), number(resp.Header, "X-TTL", 64)
	if resp.StatusCode == 429 {
		s.cooldown(key, true, ttl)
		fail(w, 429, limited)
		return
	}
	if resp.StatusCode/100 != 2 || resp.ContentLength > maxBody {
		fail(w, 502, unavailable)
		return
	}
	var body bytes.Buffer
	var buf [8192]byte
	for {
		n, e := resp.Body.Read(buf[:])
		if n > 0 {
			timer.Reset(time.Duration(t.Idle) * time.Second)
			if body.Len()+n > maxBody {
				fail(w, 502, unavailable)
				return
			}
			body.Write(buf[:n])
		}
		if e == io.EOF {
			break
		}
		if e != nil {
			if ctx.Err() != nil {
				fail(w, 504, "proxy_test_timeout")
			} else {
				fail(w, 502, unavailable)
			}
			return
		}
	}
	if left != nil && *left == 0 {
		s.cooldown(key, true, ttl)
	}
	out, ok := metadata(body.Bytes())
	if !ok {
		fail(w, 502, unavailable)
		return
	}
	out["latency_ms"] = time.Since(started).Milliseconds()
	out["rate_limit_remaining"] = left
	out["rate_limit_reset_seconds"] = ttl
	_ = json.NewEncoder(w).Encode(out)
}

func metadata(b []byte) (map[string]any, bool) {
	var raw map[string]json.RawMessage
	var status, ip string
	if !utf8.Valid(b) || json.Unmarshal(b, &raw) != nil || json.Unmarshal(raw["status"], &status) != nil || status != "success" || json.Unmarshal(raw["query"], &ip) != nil {
		return nil, false
	}
	addr, e := netip.ParseAddr(strings.TrimSpace(ip))
	if e != nil || addr.Zone() != "" {
		return nil, false
	}
	out := map[string]any{"ip": addr.String()}
	for k, name := range map[string]string{
		"continent": "continent", "continentCode": "continent_code",
		"country": "country", "countryCode": "country_code",
		"region": "region_code", "regionName": "region_name",
		"city": "city", "district": "district", "zip": "postal_code",
		"timezone": "timezone", "currency": "currency", "isp": "isp",
		"org": "organization", "as": "autonomous_system", "asname": "autonomous_system_name",
	} {
		var v string
		if raw[k] != nil && json.Unmarshal(raw[k], &v) != nil {
			return nil, false
		}
		v = strings.TrimSpace(v)
		out[name] = nil
		if v != "" {
			out[name] = v
		}
	}
	for k, name := range map[string]string{"lat": "latitude", "lon": "longitude", "offset": "utc_offset_seconds", "mobile": "mobile", "proxy": "proxy", "hosting": "hosting"} {
		var v any
		switch k {
		case "lat", "lon":
			v = new(*float64)
		case "offset":
			v = new(*int32)
		default:
			v = new(*bool)
		}
		if raw[k] != nil && json.Unmarshal(raw[k], v) != nil {
			return nil, false
		}
		out[name] = v
	}
	return out, true
}
