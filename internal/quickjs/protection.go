package quickjs

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"io"
	"strings"
)

func private(name string) bool {
	switch strings.ToLower(name) {
	case "authorization", "proxy-authorization", "x-api-key", "api_key", "apikey", "access_token", "refresh_token", "credentials", "oauth_token", "proxy_password", "billing", "settlement", "price", "quota", "headers", "auth":
		return true
	}
	return false
}

func protected(name string, root bool) bool {
	if root && strings.EqualFold(name, "type") {
		return true
	}
	switch strings.ToLower(name) {
	case "model", "stream", "service_tier", "servicetier", "previous_response_id", "previousresponseid", "id", "call_id", "callid", "tool_call_id", "tool_use_id", "item_id", "response_id", "signature", "thoughtsignature", "thought_signature", "encrypted_content", "usage", "usagemetadata", "usage_metadata", "provider", "route", "base_url", "target_url", "session_id", "conversation":
		return true
	}
	return false
}

// Compare actual paths as well as values: removing an earlier array entry can move a tool ID.
func verifyWire(ctx context.Context, before, after []byte) error {
	a, b := jsontext.NewDecoder(bytes.NewBuffer(before)), jsontext.NewDecoder(bytes.NewBuffer(after))
	for {
		oldPath, oldValue, err := nextProtected(ctx, a, false)
		if err != nil {
			return err
		}
		newPath, newValue, err := nextProtected(ctx, b, false)
		if err != nil {
			return err
		}
		if oldPath != newPath || !bytes.Equal(oldValue, newValue) {
			if newPath == "" {
				newPath = oldPath
			}
			return &Error{Stage: "wire", Path: string(newPath), cause: errors.New("protected field changed or moved")}
		}
		if oldPath == "" {
			return nil
		}
	}
}

func nextProtected(ctx context.Context, d *jsontext.Decoder, read bool) (jsontext.Pointer, jsontext.Value, error) {
	for {
		if err := ctx.Err(); err != nil {
			return "", nil, err
		}
		depth := d.StackDepth()
		parent, n := d.StackIndex(depth)
		tok, err := d.ReadToken()
		if err == io.EOF {
			return "", nil, nil
		}
		if err != nil {
			return "", nil, err
		}
		if parent != '{' || n%2 != 0 || tok.Kind() != '"' {
			continue
		}
		key := tok.String()
		if private(key) || !read && protected(key, depth == 1) {
			path := d.StackPointer()
			raw, err := d.ReadValue()
			return path, raw, err
		}
	}
}
