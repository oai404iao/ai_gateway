package consoletools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/oai404iao/ai_gateway/internal/consolehttp"
	"github.com/oai404iao/ai_gateway/internal/proxy"
	"github.com/oai404iao/ai_gateway/internal/routing"
	"github.com/oai404iao/ai_gateway/internal/transport"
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

func (s *server) resolve(w http.ResponseWriter, r *http.Request, d draft) *url.URL {
	u := proxy.Endpoint(d.URL)
	if u == nil {
		consolehttp.Error(w, 422, badConfig)
		return nil
	}
	var user, pass *string
	if d.ID != nil {
		var saved string
		err := s.db.QueryRowContext(r.Context(), `SELECT proxy_url,username,password FROM proxies WHERE id=$1`, *d.ID).Scan(&saved, &user, &pass)
		if errors.Is(err, sql.ErrNoRows) {
			consolehttp.Error(w, 404, "not found")
			return nil
		}
		if err != nil {
			consolehttp.Error(w, 500, "lookup failed")
			return nil
		}
		old := proxy.Endpoint(saved)
		if old == nil || old.Host != u.Host || old.Scheme != u.Scheme {
			if d.Username == nil && user != nil || d.Password == nil && pass != nil {
				consolehttp.Error(w, 422, "proxy_test_credentials_required")
				return nil
			}
			user, pass = nil, nil
		}
	}
	if d.Username != nil && json.Unmarshal(d.Username, &user) != nil || d.Password != nil && json.Unmarshal(d.Password, &pass) != nil {
		consolehttp.Error(w, 422, badConfig)
		return nil
	}
	if proxy.WithCredentials(u, user, pass) == nil {
		consolehttp.Error(w, 422, badConfig)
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
	cfg, err := routing.LoadPolicy(ctx, s.db)
	if err != nil {
		return timeouts{}, err
	}
	t := timeouts{cfg.Upstream.Connect, cfg.Upstream.Head, cfg.Upstream.Idle}
	if t.Head > 86400 || t.Idle > 86400 {
		return t, errors.New("invalid timeouts")
	}
	return t, nil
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
	var d draft
	if !consolehttp.Read(w, r, consolehttp.BodyLimit, &d) {
		return
	}
	if d.ID != nil && uuid.Validate(*d.ID) != nil {
		consolehttp.Error(w, 422, badConfig)
		return
	}
	u := s.resolve(w, r, d)
	if u == nil {
		return
	}
	key := sha256.Sum256([]byte(u.String()))
	if s.cooldown(key, false, nil) {
		consolehttp.Error(w, 429, limited)
		return
	}
	t, err := s.timeouts(r.Context())
	if err != nil {
		consolehttp.Error(w, 500, "lookup failed")
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", lookupURL+"?fields="+url.QueryEscape(fields)+"&lang=en", nil)
	if err != nil {
		consolehttp.Error(w, 500, unavailable)
		return
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "ai-gateway")
	started := time.Now()
	tr := transport.New(transport.Options{Proxy: u, Connect: time.Duration(t.Connect) * time.Second, Head: time.Duration(t.Head) * time.Second})
	defer tr.CloseIdleConnections()
	resp, err := tr.RoundTrip(req)
	if err != nil {
		var ne net.Error
		if ctx.Err() != nil || errors.Is(err, transport.ErrUploadTimeout) || errors.As(err, &ne) && ne.Timeout() {
			consolehttp.Error(w, 504, "proxy_test_timeout")
		} else {
			consolehttp.Error(w, 502, unavailable)
		}
		return
	}
	defer resp.Body.Close()
	timer := time.AfterFunc(time.Duration(t.Idle)*time.Second, cancel)
	defer timer.Stop()
	left, ttl := number(resp.Header, "X-RL", 32), number(resp.Header, "X-TTL", 64)
	if resp.StatusCode == 429 {
		s.cooldown(key, true, ttl)
		consolehttp.Error(w, 429, limited)
		return
	}
	if resp.StatusCode/100 != 2 || resp.ContentLength > maxBody {
		consolehttp.Error(w, 502, unavailable)
		return
	}
	var body bytes.Buffer
	var buf [8192]byte
	for {
		n, e := resp.Body.Read(buf[:])
		if n > 0 {
			timer.Reset(time.Duration(t.Idle) * time.Second)
			if body.Len()+n > maxBody {
				consolehttp.Error(w, 502, unavailable)
				return
			}
			body.Write(buf[:n])
		}
		if e == io.EOF {
			break
		}
		if e != nil {
			if ctx.Err() != nil {
				consolehttp.Error(w, 504, "proxy_test_timeout")
			} else {
				consolehttp.Error(w, 502, unavailable)
			}
			return
		}
	}
	if left != nil && *left == 0 {
		s.cooldown(key, true, ttl)
	}
	out, ok := metadata(body.Bytes())
	if !ok {
		consolehttp.Error(w, 502, unavailable)
		return
	}
	out["latency_ms"] = time.Since(started).Milliseconds()
	out["rate_limit_remaining"] = left
	out["rate_limit_reset_seconds"] = ttl
	consolehttp.Write(w, 200, out)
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
