package transform

import (
	"net/http"
	"strings"

	"github.com/oai404iao/ai_gateway/internal/target"
)

type headerOp struct{ kind, from, to string }

func protected(name string, response bool) bool {
	if !response {
		switch strings.ToLower(name) {
		case "cookie", "api-key", "x-api-key", "x-goog-api-key":
			return true
		}
		return !target.ValidHeader(name)
	}
	switch strings.ToLower(name) {
	case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization", "proxy-connection", "te", "trailer", "transfer-encoding", "upgrade", "content-length", "content-encoding":
		return true
	case "content-type", "set-cookie":
		return true
	}
	return false
}

func compileHeaders(raw any, response bool) ([]headerOp, error) {
	o, ok := raw.(object)
	if !ok || !fields(o, "set", "remove", "rename") {
		return nil, errHeader
	}
	seen := map[string]bool{}
	name := func(k string) string {
		if k == "" || protected(k, response) {
			return ""
		}
		for _, r := range k {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", r)) {
				return ""
			}
		}
		k = http.CanonicalHeaderKey(k)
		if seen[k] {
			return ""
		}
		seen[k] = true
		return k
	}
	var ops []headerOp
	for _, kind := range []string{"set", "remove", "rename"} {
		x, ok := o[kind]
		if !ok {
			continue
		}
		if kind == "remove" {
			list, ok := x.([]any)
			if !ok {
				return nil, errHeader
			}
			for _, v := range list {
				k, _ := v.(string)
				k = name(k)
				if k == "" {
					return nil, errHeader
				}
				ops = append(ops, headerOp{kind, k, ""})
			}
			continue
		}
		m, ok := x.(object)
		if !ok {
			return nil, errHeader
		}
		for k, v := range m {
			k = name(k)
			text, ok := v.(string)
			if k == "" || !ok {
				return nil, errHeader
			}
			if kind == "rename" {
				text = name(text)
				if text == "" {
					return nil, errHeader
				}
			} else if strings.IndexFunc(text, func(r rune) bool { return r < 32 && r != '\t' || r == 127 }) >= 0 {
				return nil, errHeader
			}
			ops = append(ops, headerOp{kind, k, text})
		}
	}
	return ops, nil
}

func applyHeaders(h http.Header, ops []headerOp, response bool) error {
	if len(ops) == 0 {
		return nil
	}
	if h == nil {
		return errHeader
	}
	block := map[string]bool{}
	for _, v := range h.Values("Connection") {
		for _, name := range strings.Split(v, ",") {
			block[http.CanonicalHeaderKey(strings.TrimSpace(name))] = true
		}
	}
	for _, op := range ops {
		if block[op.from] || protected(op.from, response) || op.kind == "rename" && (block[op.to] || protected(op.to, response)) {
			return errHeader
		}
	}
	for _, op := range ops {
		switch op.kind {
		case "set":
			h.Set(op.from, op.to)
		case "remove":
			h.Del(op.from)
		case "rename":
			for _, v := range h.Values(op.from) {
				h.Add(op.to, v)
			}
			h.Del(op.from)
		}
	}
	return nil
}

func (p *Plan) RequestHeaders(h http.Header) error { return applyHeaders(h, p.requestHeaders, false) }

// RenamesRequestHeader reports whether a client value ends up renamed to the target after both layers.
func (p *Plan) RenamesRequestHeader(from, to string) bool {
	from, to = http.CanonicalHeaderKey(from), http.CanonicalHeaderKey(to)
	renamed := false
	for _, op := range p.requestHeaders {
		if op.from != from {
			continue
		}
		if op.kind != "rename" {
			return false
		}
		from = op.to
		renamed = true
	}
	return renamed && from == to
}

func (p *Plan) UsesRequestHeader(name string) bool {
	name = http.CanonicalHeaderKey(name)
	for _, op := range p.requestHeaders {
		if op.from == name || op.kind == "rename" && op.to == name {
			return true
		}
	}
	return false
}

func (p *Plan) ResponseHeaders(h http.Header) error { return applyHeaders(h, p.responseHeaders, true) }
