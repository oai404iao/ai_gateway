package proxy

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func TestBypass(t *testing.T) {
	rules := []string{"LOCAL.test.", "*.example.test"}
	if !Bypass("local.test", rules) || !Bypass("api.EXAMPLE.test", rules) || Bypass("example.test", rules) || Bypass("notexample.test", rules) {
		t.Fatal("proxy exclusions must match an exact host or a subdomain")
	}
}

func TestLocalSOCKS(t *testing.T) {
	for _, scheme := range []string{"socks4", "socks5"} {
		t.Run(scheme, func(t *testing.T) {
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			u := Endpoint(scheme + "://" + ln.Addr().String())
			if scheme == "socks5" {
				user, pass := "test", "pass"
				u = WithCredentials(u, &user, &pass)
			}
			tr := new(http.Transport)
			Configure(tr, u, time.Second)
			done := make(chan error, 1)
			go func() {
				c, e := tr.DialContext(t.Context(), "tcp", "127.0.0.1:8443")
				if e == nil {
					c.Close()
				}
				done <- e
			}()
			ln.(*net.TCPListener).SetDeadline(time.Now().Add(2 * time.Second))
			c, err := ln.Accept()
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(time.Second))
			exchange := func(want, reply []byte) {
				t.Helper()
				got := make([]byte, len(want))
				if _, e := io.ReadFull(c, got); e != nil || !bytes.Equal(want, got) {
					t.Fatal("unexpected SOCKS handshake")
				}
				if _, e := c.Write(reply); e != nil {
					t.Fatal(e)
				}
			}
			if scheme == "socks5" {
				exchange([]byte{5, 2, 0, 2}, []byte{5, 2})
				exchange([]byte("\x01\x04test\x04pass"), []byte{1, 0})
				exchange([]byte{5, 1, 0, 1, 127, 0, 0, 1, 32, 251}, []byte{5, 0, 0, 1, 127, 0, 0, 1, 32, 251})
			} else {
				exchange([]byte{4, 1, 32, 251, 127, 0, 0, 1, 0}, []byte{0, 90, 0, 0, 0, 0, 0, 0})
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestNeverFallback(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("direct request reached origin") }))
	defer origin.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	for _, scheme := range []string{"invalid", "http", "https", "socks4", "socks4a", "socks5", "socks5h"} {
		t.Run(scheme, func(t *testing.T) {
			tr := new(http.Transport)
			defer tr.CloseIdleConnections()
			Configure(tr, Endpoint(scheme+"://"+addr), time.Second)
			client := &http.Client{Transport: tr, Timeout: 2 * time.Second}
			resp, e := client.Get(origin.URL)
			if e == nil {
				resp.Body.Close()
				t.Fatal("unavailable proxy allowed request")
			}
		})
	}
	tr := new(http.Transport)
	Configure(tr, &url.URL{Scheme: "unknown"}, time.Second)
	if _, err := tr.DialContext(t.Context(), "tcp", origin.Listener.Addr().String()); err == nil {
		t.Fatal("unknown scheme bypassed proxy")
	}
}
