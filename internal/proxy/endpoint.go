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
	port := u.Port()
	if port == "" {
		switch u.Scheme {
		case "http":
			port = "80"
		case "https":
			port = "443"
		case "socks4", "socks4a", "socks5", "socks5h":
			port = "1080"
		}
	}
	switch u.Scheme {
	case "http", "https", "socks4", "socks4a", "socks5", "socks5h":
	default:
		return nil
	}
	n, e := strconv.ParseUint(port, 10, 16)
	if e != nil || n == 0 {
		return nil
	}
	return &url.URL{Scheme: u.Scheme, Host: net.JoinHostPort(strings.ToLower(u.Hostname()), strconv.FormatUint(n, 10))}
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
