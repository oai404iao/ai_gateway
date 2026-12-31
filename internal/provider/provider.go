package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/klauspost/compress/zstd"
	"github.com/oai404iao/ai_gateway/internal/body"
	"github.com/oai404iao/ai_gateway/internal/clientinfo"
	"github.com/oai404iao/ai_gateway/internal/transform"
	"github.com/oai404iao/ai_gateway/internal/upstream"
	"golang.org/x/net/http/httpguts"
)

type Definition interface {
	Provider
	Descriptor() Descriptor
}

type Provider interface {
	Prepare(context.Context, Input) (*http.Request, error)
	Observer(operation string, sse bool) upstream.Observation
}

// MetadataPolicy narrows an attempt's private header map before renames and
// returns the transformed JSON shared by pricing and Prepare.
type MetadataPolicy interface {
	FilterHeaders(Input, *transform.Plan) error
	FilterJSON(Input) ([]byte, error)
}

func UsesSessionSeed(p Provider, client clientinfo.Client) bool {
	owner, ok := p.(interface{ UsesSessionSeed(clientinfo.Client) bool })
	return ok && owner.UsesSessionSeed(client)
}

type Input struct {
	ID, Base, Path, Query, Operation string
	Credential                       Credential
	Compression                      string
	Client                           clientinfo.Client
	FilterClientMetadata, Stream     bool
	TierFromHeader                   string
	SessionSeed                      *[32]byte
	Affinity                         *[32]byte
	MappedSessionID                  string
	MappedCacheKey                   bool
	Headers                          http.Header
	Body                             []byte
	ValidateBody                     func([]byte) error
	Upload                           io.ReadCloser
	NewEditFile                      func() (body.EditFile, error)
	Settings                         json.RawMessage
}

var ErrUnavailable = errors.New("provider configuration unavailable")
var ErrInvalid = errors.New("invalid provider request")

func (in *Input) Transform(p Provider, plan *transform.Plan, upstreamUserAgent string) error {
	if err := in.PrepareTransform(p, plan); err != nil {
		return err
	}
	return in.ApplyRequestHeaders(plan, upstreamUserAgent)
}

func (in *Input) PrepareTransform(p Provider, plan *transform.Plan) error {
	return in.PrepareTransformWith(p, plan, plan.RequestJSON)
}

func (in *Input) PrepareTransformWith(p Provider, plan *transform.Plan, rewrite func([]byte) ([]byte, error)) error {
	rules, ok := p.(MetadataPolicy)
	if !ok && in.FilterClientMetadata {
		return ErrInvalid
	}
	if ok {
		if err := rules.FilterHeaders(*in, plan); err != nil {
			return err
		}
	}
	if in.Operation == "images_edit" {
		return nil
	}
	var err error
	in.Body, err = rewrite(in.Body)
	if err == nil && ok {
		in.Body, err = rules.FilterJSON(*in)
	}
	return err
}

func (in *Input) ApplyRequestHeaders(plan *transform.Plan, upstreamUserAgent string) error {
	if err := plan.RequestHeaders(in.Headers); err != nil {
		return err
	}
	if upstreamUserAgent != "" {
		in.Headers.Set("User-Agent", upstreamUserAgent)
	}
	if in.Operation != "images_edit" {
		in.Headers.Set("Content-Type", "application/json")
	}
	return nil
}

func (in Input) Request(ctx context.Context) (*http.Request, error) {
	h := in.Headers
	var source io.Reader = in.Upload
	if source == nil {
		b := in.Body
		if in.ValidateBody != nil {
			if err := in.ValidateBody(b); err != nil {
				return nil, err
			}
		}
		if in.Compression == "zstd" && in.Operation != "responses-ws" {
			z, err := zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
			if err != nil {
				return nil, err
			}
			b = z.EncodeAll(b, nil)
			z.Close()
			h.Set("Content-Encoding", "zstd")
		}
		source = bytes.NewReader(b)
	}
	target := strings.TrimRight(in.Base, "/") + in.Path
	if in.Query != "" {
		target += "?" + in.Query
	}
	method := "POST"
	if in.Operation == "responses-ws" {
		method = "GET"
		target = "ws" + strings.TrimPrefix(target, "http")
		h.Del("Content-Type")
	} else if h.Get("Range") != "" {
		h.Set("Accept-Encoding", "identity")
	} else {
		h.Set("Accept-Encoding", "gzip, deflate, br, zstd")
	}
	req, err := http.NewRequestWithContext(ctx, method, target, source)
	if err != nil {
		if in.Upload != nil {
			in.Upload.Close()
		}
		return nil, err
	}
	req.GetBody = nil
	req.Header = h
	return req, nil
}

func IsOperationEndpoint(base, operation string) bool {
	var suffix string
	switch operation {
	case "chat_completion":
		suffix = "/chat/completions"
	case "responses":
		suffix = "/responses"
	default:
		return false
	}
	u, err := url.Parse(base)
	return err == nil && strings.HasSuffix(strings.TrimRight(u.EscapedPath(), "/"), suffix)
}

func Validate(req *http.Request, base string) error {
	return ValidatePrepared(req, base, "", "")
}

func ValidatePrepared(req *http.Request, base, kind, operation string) error {
	u, err := url.Parse(base)
	if err != nil || req == nil || req.URL == nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return ErrInvalid
	}
	v := req.URL
	scheme := u.Scheme
	if req.Method == "GET" {
		scheme = "ws" + strings.TrimPrefix(scheme, "http")
	} else if req.Method != "POST" {
		return ErrInvalid
	}
	if v.Scheme != scheme || v.Host == "" || v.Host != u.Host || req.Host != v.Host || v.User != nil || v.Fragment != "" || v.Opaque != "" || req.RequestURI != "" {
		return ErrInvalid
	}
	basePath := strings.TrimRight(u.EscapedPath(), "/")
	if kind == "general" && IsOperationEndpoint(base, operation) {
		if req.Method != "POST" || v.EscapedPath() != basePath {
			return ErrInvalid
		}
	} else if !strings.HasPrefix(v.EscapedPath(), basePath+"/") {
		return ErrInvalid
	}
	if strings.ContainsAny(v.Path, "\\\x00\r\n") {
		return ErrInvalid
	}
	for segment := range strings.SplitSeq(v.Path, "/") {
		if segment == "." || segment == ".." {
			return ErrInvalid
		}
	}
	for k, vs := range req.Header {
		switch strings.ToLower(k) {
		case "host", "connection", "transfer-encoding", "content-length", "proxy-authorization", "upgrade", "trailer", "te":
			return ErrInvalid
		}
		if !httpguts.ValidHeaderFieldName(k) {
			return ErrInvalid
		}
		for _, v := range vs {
			if !httpguts.ValidHeaderFieldValue(v) {
				return ErrInvalid
			}
		}
	}
	return nil
}
