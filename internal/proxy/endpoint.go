package proxy

import (
	"net"
	"net/url"
	"strconv"
	"strings"
)

func Endpoint(raw string) *url.URL {
	u, e := url.Parse(raw)
	if e != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Path != "" && u.Path != "/" || strings.ContainsAny(raw, "#\\") || strings.HasSuffix(u.Host, ":") {
		return nil
	}
	var port uint64
	switch u.Scheme {
	case "http":
		port = 80
	case "https":
		port = 443
	case "socks4", "socks4a", "socks5", "socks5h":
		port = 1080
	default:
		return nil
	}
	if rawPort := u.Port(); rawPort != "" {
		port, e = strconv.ParseUint(rawPort, 10, 16)
		if e != nil || port == 0 {
			return nil
		}
	}
	return &url.URL{Scheme: u.Scheme, Host: net.JoinHostPort(strings.ToLower(u.Hostname()), strconv.FormatUint(port, 10))}
}

func Bypass(host string, rules []string) bool {
	host = strings.ToLower(host)
	for _, rule := range rules {
		rule = strings.ToLower(strings.TrimSuffix(rule, "."))
		if rule == host || strings.HasPrefix(rule, "*.") && strings.HasSuffix(host, rule[1:]) {
			return true
		}
	}
	return false
}

func WithCredentials(u *url.URL, user, pass *string) *url.URL {
	if u == nil {
		return nil
	}
	if user == nil && pass == nil {
		return u
	}
	if strings.HasPrefix(u.Scheme, "socks4") || strings.HasPrefix(u.Scheme, "socks5") && (user == nil || pass == nil) {
		return nil
	}
	for _, part := range []*string{user, pass} {
		if part != nil && (strings.TrimSpace(*part) == "" || strings.ContainsAny(*part, "\r\n\x00") || strings.HasPrefix(u.Scheme, "socks") && len(*part) > 255) {
			return nil
		}
	}
	var username, password string
	if user != nil {
		username = *user
	}
	if pass != nil {
		password = *pass
	}
	u.User = url.UserPassword(username, password)
	return u
}
