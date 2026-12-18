package proxy

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	xproxy "golang.org/x/net/proxy"
)

var errProxy = errors.New("proxy unavailable")

// Configure installs an explicit proxy on a fresh transport. Invalid configurations fail closed.
func Configure(tr *http.Transport, u *url.URL, timeout time.Duration) {
	tr.Proxy = nil
	tr.DialContext = func(context.Context, string, string) (net.Conn, error) { return nil, errProxy }
	if u == nil {
		return
	}
	dialer := &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}
	var socks xproxy.ContextDialer
	switch u.Scheme {
	case "http", "https":
		tr.Proxy = http.ProxyURL(u)
		tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			if address != u.Host {
				return nil, errProxy
			}
			return dialer.DialContext(ctx, network, u.Host)
		}
		return
	case "socks4", "socks4a":
		if u.User != nil {
			return
		}
	case "socks5", "socks5h":
		var auth *xproxy.Auth
		if u.User != nil {
			password, _ := u.User.Password()
			auth = &xproxy.Auth{User: u.User.Username(), Password: password}
		}
		d, err := xproxy.SOCKS5("tcp", u.Host, auth, dialer)
		if err != nil {
			return
		}
		var ok bool
		socks, ok = d.(xproxy.ContextDialer)
		if !ok {
			return
		}
	default:
		return
	}
	tr.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		ctx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		host, port, err := net.SplitHostPort(address)
		if err != nil {
			return nil, errProxy
		}
		if u.Scheme == "socks5" {
			ips, e := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			if e != nil || len(ips) == 0 {
				return nil, errProxy
			}
			address = net.JoinHostPort(ips[0].String(), port)
		}
		if socks != nil {
			return socks.DialContext(ctx, network, address)
		}
		return dialSOCKS4(ctx, u, host, port)
	}
}

func dialSOCKS4(ctx context.Context, u *url.URL, host, port string) (net.Conn, error) {
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil || n == 0 || len(host) > 255 || host == "" {
		return nil, errProxy
	}
	packet := []byte{4, 1, byte(n >> 8), byte(n), 0, 0, 0, 1, 0}
	if u.Scheme == "socks4a" && net.ParseIP(host) == nil {
		packet = append(packet, host...)
		packet = append(packet, 0)
	} else {
		ips, e := net.DefaultResolver.LookupIP(ctx, "ip4", host)
		if e != nil || len(ips) == 0 || ips[0].To4() == nil {
			return nil, errProxy
		}
		copy(packet[4:8], ips[0].To4())
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", u.Host)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	var response [8]byte
	if _, err = conn.Write(packet); err == nil {
		_, err = io.ReadFull(conn, response[:])
	}
	if err != nil || response[0] != 0 || response[1] != 90 || !stop() {
		conn.Close()
		return nil, errProxy
	}
	return conn, nil
}
