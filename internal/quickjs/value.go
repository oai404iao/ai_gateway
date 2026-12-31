package quickjs

import (
	"bytes"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"io"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
)

// Unopened subtrees borrow the original bytes, including number lexemes and media.
type value struct {
	raw      jsontext.Value
	keys     []string
	children []*value
	parent   *value
	dirty    bool
}

func rawValue(b []byte) *value { return &value{raw: b} }
func (v *value) touch() {
	for ; v != nil && !v.dirty; v = v.parent {
		v.dirty = true
	}
}

func (v *value) insert(index int, item *value) {
	v.touch()
	item.parent = v
	v.children = slices.Insert(v.children, index, item)
}

func (v *value) kind() jsontext.Kind {
	if v == nil {
		return 0
	}
	return v.raw.Kind()
}

func (v *value) open() {
	if v == nil || v.children != nil || v.kind() != '{' && v.kind() != '[' {
		return
	}
	d := jsontext.NewDecoder(bytes.NewBuffer(v.raw))
	_, _ = d.ReadToken()
	v.children = []*value{}
	for d.PeekKind() != '}' && d.PeekKind() != ']' {
		if len(v.children) >= 65536 {
			panic(errors.New("script collection budget exceeded"))
		}
		if v.kind() == '{' {
			k, err := d.ReadToken()
			if err != nil {
				panic(err)
			}
			v.keys = append(v.keys, k.String())
		}
		b, err := d.ReadValue()
		if err != nil {
			panic(err)
		}
		v.children = append(v.children, &value{raw: b, parent: v})
	}
}

func (v *value) index(key string) int {
	v.open()
	switch v.kind() {
	case '{':
		return slices.Index(v.keys, key)
	case '[':
		i, err := strconv.Atoi(key)
		if err == nil && i >= 0 && i < len(v.children) && strconv.Itoa(i) == key {
			return i
		}
	}
	return -1
}

func (v *value) get(path ...string) *value {
	for _, key := range path {
		i := v.index(key)
		if i < 0 {
			return nil
		}
		v = v.children[i]
	}
	return v
}

func (v *value) text() string {
	var s string
	if v.kind() == '"' && len(v.raw) <= maxValue {
		_ = json.Unmarshal(v.raw, &s)
	}
	return s
}

func (v *value) put(key string, x *value) error {
	i := v.index(key)
	v.touch()
	if x != nil {
		x.parent = v
	}
	switch {
	case x == nil:
		if i >= 0 {
			v.children = slices.Delete(v.children, i, i+1)
			if v.kind() == '{' {
				v.keys = slices.Delete(v.keys, i, i+1)
			}
		}
	case i >= 0:
		v.children[i] = x
	case v.kind() == '{':
		v.keys = append(v.keys, key)
		v.children = append(v.children, x)
	default:
		return errors.New("invalid array index or non-object parent")
	}
	return nil
}

func (v *value) appendTo(b []byte) []byte {
	if !v.dirty || v.children == nil {
		return append(b, v.raw...)
	}
	b = append(b, byte(v.kind()))
	for i, x := range v.children {
		if i > 0 {
			b = append(b, ',')
		}
		if v.kind() == '{' {
			k, _ := json.Marshal(v.keys[i])
			b = append(b, k...)
			b = append(b, ':')
		}
		b = x.appendTo(b)
	}
	if v.kind() == '{' {
		return append(b, '}')
	}
	return append(b, ']')
}

func (v *value) read(raw bool) (string, error) {
	if v == nil {
		return "", nil
	}
	if len(v.raw) > maxValue {
		return "", errors.New("field exceeds script I/O budget")
	}
	b := v.raw
	if v.dirty && v.children != nil {
		b = v.appendTo(nil)
	}
	if len(b) > maxValue {
		return "", errors.New("field exceeds script I/O budget")
	}
	if !raw && !safeNumbers(b) {
		return "", errors.New("unsafe JSON number; use getRaw")
	}
	return string(b), nil
}

func safeNumbers(b []byte) bool {
	d := jsontext.NewDecoder(bytes.NewBuffer(b))
	for {
		tok, err := d.ReadToken()
		if err != nil {
			return err == io.EOF
		}
		if tok.Kind() != '0' {
			continue
		}
		s := tok.String()
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || len(s) > 128 || math.Abs(f) > 9007199254740991 {
			return false
		}
		canonical := strconv.FormatFloat(f, 'g', -1, 64)
		if canonical == s {
			continue
		}
		if f == 0 {
			if i := strings.IndexAny(s, "eE"); i >= 0 {
				s = s[:i]
			}
			if strings.Trim(s, "-0.") != "" {
				return false
			}
			continue
		}
		a, ok := new(big.Rat).SetString(s)
		if !ok {
			return false
		}
		z, _ := new(big.Rat).SetString(canonical)
		if a.Cmp(z) != 0 {
			return false
		}
	}
}
