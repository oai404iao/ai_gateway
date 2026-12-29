// Package target validates the exact destinations and headers of upstream credentials.
package target

import (
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/oai404iao/ai_gateway/docs/reference"
)

var invalid = errors.New("invalid upstream base URL")

// NormalizeBase preserves case and escaped bytes in the path, including repeated interior slashes.
func NormalizeBase(raw string) (string, error) {
	if strings.ContainsAny(raw, "\\?#") || strings.IndexFunc(raw, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) >= 0 {
		return "", invalid
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Scheme != "https" && u.Scheme != "http" || strings.HasSuffix(u.Host, ":") || strings.Contains(u.Host, "%") {
		return "", invalid
	}
	u.Host = strings.ToLower(u.Host)
	if port := u.Port(); port != "" {
		p, err := strconv.ParseUint(port, 10, 16)
		if err != nil || p == 0 {
			return "", invalid
		}
		u.Host = strings.TrimSuffix(u.Host, ":"+port)
		if !(p == 443 && u.Scheme == "https" || p == 80 && u.Scheme == "http") {
			u.Host += ":" + strconv.FormatUint(p, 10)
		}
	}
	return strings.TrimRight(u.ResolveReference(u).String(), "/"), nil
}

var token = regexp.MustCompile("^[!#$%&'*+.^_`|~A-Za-z0-9-]+$")
var contract struct {
	Headers struct {
		Allow    []string `json:"allow"`
		Prefixes []string `json:"allow_prefixes"`
		Ignore   []string `json:"ignore"`
	} `json:"client_headers"`
}

func init() {
	if json.Unmarshal(reference.RequestAllowlists, &contract) != nil || len(contract.Headers.Ignore) == 0 {
		panic("missing ignored header contract")
	}
}

func ValidHeader(name string) bool {
	if !token.MatchString(name) {
		return false
	}
	name = strings.ToLower(name)
	switch name {
	case "authorization", "host", "content-length", "content-encoding", "connection", "transfer-encoding", "accept-encoding", "proxy-authorization", "proxy-authenticate", "keep-alive", "te", "trailer", "upgrade", "proxy-connection", "content-type",
		"openai-service-tier", "x-codex-routing-hint", "x-original-url", "x-rewrite-url":
		return false
	}
	return !strings.HasPrefix(name, "sec-websocket-") && !slices.Contains(contract.Headers.Ignore, name)
}
