// Package continuation proves Responses history prefixes without retaining a conversation.
package continuation

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"encoding/json/jsontext"
	"hash"
	"io"
	"maps"
	"slices"
)

type Digest [sha256.Size]byte
type object = map[string]any

// ValidJSON runs before provider normalization, which also parses the embedded
// turn metadata and could otherwise hide duplicate keys in that inner object.
func ValidJSON(body []byte) bool {
	r := read(body)
	if r.PeekKind() != '{' {
		return jsontext.Value(body).IsValid()
	}
	if _, err := r.ReadToken(); err != nil {
		return false
	}
	for r.PeekKind() != '}' {
		key, err := r.ReadToken()
		if err != nil {
			return false
		}
		if key.String() == "client_metadata" {
			v, ok := r.value()
			meta, _ := v.(object)
			if !ok || !stableMetadata(meta) {
				return false
			}
		} else if _, err := r.ReadValue(); err != nil {
			return false
		}
	}
	if _, err := r.ReadToken(); err != nil {
		return false
	}
	_, err := r.ReadToken()
	return err == io.EOF
}

// jsontext rejects duplicate decoded names and invalid Unicode. Never round numbers
// through float64, including in opaque provider metadata.
type reader struct {
	*jsontext.Decoder
	left int
}

func read(body []byte) reader {
	return reader{jsontext.NewDecoder(bytes.NewBuffer(body)), 1 << 20}
}

func (r *reader) value() (any, bool) {
	r.left--
	if r.left < 0 || r.StackDepth() > 128 {
		return nil, false
	}
	tok, err := r.ReadToken()
	if err != nil {
		return nil, false
	}
	switch tok.Kind() {
	case '{':
		m := object{}
		for r.PeekKind() != '}' {
			key, err := r.ReadToken()
			if err != nil {
				return nil, false
			}
			name := key.String()
			v, ok := r.value()
			if !ok {
				return nil, false
			}
			m[name] = v
		}
		_, err = r.ReadToken()
		return m, err == nil
	case '[':
		a := []any{}
		for r.PeekKind() != ']' {
			v, ok := r.value()
			if !ok {
				return nil, false
			}
			a = append(a, v)
		}
		_, err = r.ReadToken()
		return a, err == nil
	case '"':
		return tok.String(), true
	case '0':
		return json.Number(tok.String()), true
	case 'n':
		return nil, true
	case 't', 'f':
		return tok.Bool(), true
	}
	return nil, false
}

func decode(body []byte) object {
	r := read(body)
	v, ok := r.value()
	if _, err := r.ReadToken(); !ok || err != io.EOF {
		return nil
	}
	m, _ := v.(object)
	return m
}

func header(h hash.Hash, tag byte, n int) {
	var buf [1 + binary.MaxVarintLen64]byte
	buf[0] = tag
	h.Write(binary.AppendUvarint(buf[:1], uint64(n)))
}

func field(h hash.Hash, tag byte, s string) {
	header(h, tag, len(s))
	io.WriteString(h, s)
}

type projectedArgs string

func encode(h hash.Hash, v any) {
	switch v := v.(type) {
	case nil:
		h.Write([]byte{'n'})
	case bool:
		if v {
			h.Write([]byte{'t'})
		} else {
			h.Write([]byte{'f'})
		}
	case string:
		field(h, 's', v)
	case json.Number:
		field(h, 'd', string(v))
	case projectedArgs:
		field(h, 'p', string(v))
	case object:
		header(h, '{', len(v))
		for _, k := range slices.Sorted(maps.Keys(v)) {
			field(h, 's', k)
			encode(h, v[k])
		}
	case []any:
		header(h, '[', len(v))
		for _, e := range v {
			encode(h, e)
		}
	default:
		panic("non-JSON value")
	}
}

func digest(domain string, v any) Digest {
	h := sha256.New()
	io.WriteString(h, domain)
	encode(h, v)
	return Digest(h.Sum(nil))
}

func Scope(parts ...string) Digest {
	h := sha256.New()
	io.WriteString(h, "gw/ws/v1/scope")
	for _, s := range parts {
		field(h, 's', s)
	}
	return Digest(h.Sum(nil))
}

var initial Digest = sha256.Sum256([]byte("gw/ws/v1/seq"))

func (d Digest) add(item Digest) Digest {
	var buf [65]byte
	buf[0] = 1
	copy(buf[1:], d[:])
	copy(buf[33:], item[:])
	return sha256.Sum256(buf[:])
}

func strict(m object) Digest { return digest("\x02", m) }

func piDigest(m object, exact Digest) Digest {
	args, ok := m["arguments"].(string)
	if m["type"] != "function_call" || !ok || len(args) > 256<<10 {
		return exact
	}
	for k := range m {
		switch k {
		case "id", "type", "name", "namespace", "call_id", "status", "arguments":
		default:
			return exact
		}
	}
	raw := jsontext.Value(args)
	if raw.Kind() != '{' || raw.Compact(jsontext.AllowDuplicateNames(false), jsontext.AllowInvalidUTF8(false)) != nil {
		return exact
	}
	m["arguments"] = projectedArgs(raw)
	d := strict(m)
	m["arguments"] = args
	return d
}
