package consoletools

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/oai404iao/ai_gateway/internal/proxy"
)

func TestProxyOnly(t *testing.T) {
	for _, scheme := range []string{"socks4a", "socks5h"} {
		t.Run(scheme, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			done := make(chan error, 1)
			go func() {
				c, err := listener.Accept()
				if err != nil {
					done <- err
					return
				}
				defer c.Close()
				c.SetDeadline(time.Now().Add(3 * time.Second))
				expect := func(want []byte) bool {
					got := make([]byte, len(want))
					_, err := io.ReadFull(c, got)
					return err == nil && bytes.Equal(want, got)
				}
				if scheme == "socks4a" {
					if !expect(append([]byte{4, 1, 0, 80, 0, 0, 0, 1, 0}, lookupHost+"\x00"...)) {
						done <- fmt.Errorf("invalid SOCKS4a handshake")
						return
					}
					c.Write([]byte{0, 90, 0, 0, 0, 0, 0, 0})
				} else {
					if !expect([]byte{5, 1, 0}) {
						done <- fmt.Errorf("invalid SOCKS5 greeting")
						return
					}
					c.Write([]byte{5, 0})
					if !expect(append([]byte{5, 1, 0, 3, byte(len(lookupHost))}, lookupHost+"\x00\x50"...)) {
						done <- fmt.Errorf("unexpected SOCKS5 target")
						return
					}
					c.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 80})
				}
				r, err := http.ReadRequest(bufio.NewReader(c))
				if err != nil || r.Host != lookupHost || r.URL.Path != "/json/" || r.Header.Get("Proxy-Authorization") != "" {
					done <- fmt.Errorf("unexpected origin request")
					return
				}
				_, err = io.WriteString(c, "HTTP/1.1 204 No Content\r\nConnection: close\r\n\r\n")
				done <- err
			}()
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, "GET", lookupURL, nil)
			tr := new(http.Transport)
			proxy.Configure(tr, proxy.Endpoint(scheme+"://"+listener.Addr().String()), 2*time.Second)
			defer tr.CloseIdleConnections()
			resp, err := tr.RoundTrip(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != 204 {
				t.Fatal(resp.StatusCode)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestEndpointValidation(t *testing.T) {
	for _, raw := range []string{"foo", "http://u:p@localhost", "https://x/?test", "socks4a://localhost/abc", "http://localhost:0", "https://x#fragment", "file:///example", "http://localhost:65536"} {
		if proxy.Endpoint(raw) != nil {
			t.Fatal("invalid proxy accepted")
		}
	}
	if proxy.Endpoint("https://EXAMPLE.test/").String() != proxy.Endpoint("https://example.test:443").String() {
		t.Fatal("equivalent endpoint mismatch")
	}
	for _, body := range []string{`{}`, `{"status":"fail","query":"127.0.0.1"}`, `{"status":"success","query":"not an IP"}`, `{"status":"success","query":"::1","proxy":1}`} {
		if _, ok := metadata([]byte(body)); ok {
			t.Fatal("malformed provider reply accepted")
		}
	}
}
