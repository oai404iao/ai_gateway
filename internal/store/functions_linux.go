package store

import (
	"crypto/md5"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	sqlite "github.com/ncruces/go-sqlite3"
)

const timestamp = "2006-01-02T15:04:05.000000Z"

var decimalPattern = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]*[1-9])?$`)

func decimal(s string, p, scale int) (*big.Rat, bool) {
	if len(s) > 31 || s == "-0" || p < 1 || p > 28 || scale < 0 || scale > p || !decimalPattern.MatchString(s) {
		return nil, false
	}
	whole, fraction, _ := strings.Cut(strings.TrimPrefix(s, "-"), ".")
	if (whole != "0" && len(whole) > p-scale) || len(fraction) > scale {
		return nil, false
	}
	return new(big.Rat).SetString(s)
}

func validUUID(s string) bool {
	id, err := uuid.Parse(s)
	return err == nil && id.String() == s
}

func validJSON(s string) bool {
	if !utf8.ValidString(s) || !json.Valid([]byte(s)) {
		return false
	}
	d := json.NewDecoder(strings.NewReader(s))
	for {
		tok, err := d.Token()
		if err == io.EOF {
			return true
		}
		if err != nil {
			return false
		}
		if v, ok := tok.(string); ok && strings.ContainsRune(v, 0) {
			return false
		}
	}
}

func array(s string) ([]any, bool) {
	var a []any
	if json.Unmarshal([]byte(s), &a) != nil || a == nil {
		return nil, false
	}
	for _, v := range a {
		if _, ok := v.(string); v != nil && !ok {
			return nil, false
		}
	}
	return a, true
}

func registerFunctions(c *sqlite.Conn, clock *time.Time) error {
	if err := registerCollations(c); err != nil {
		return err
	}
	c.CommitHook(func() bool { *clock = time.Time{}; return true })
	c.RollbackHook(func() { *clock = time.Time{} })
	const pure = sqlite.INNOCUOUS | sqlite.DETERMINISTIC
	for name, n := range map[string]int{
		"ag_decimal_valid":  3,
		"ag_decimal_cmp":    2,
		"ag_uuid_valid":     1,
		"ag_time_valid":     1,
		"ag_date_valid":     1,
		"ag_array_valid":    2,
		"ag_array_contains": 2,
		"ag_array_position": 2,
		"ag_array_subset":   2,
		"ag_json_valid":     1,
		"ag_regex":          2,
		"ag_lower":          1,
		"ag_md5_uuid":       1,
		"ag_now":            0,
		"ag_set_time":       1,
	} {
		flags := pure
		if name == "ag_now" {
			flags = sqlite.INNOCUOUS
		}
		if name == "ag_set_time" {
			flags = sqlite.DIRECTONLY
		}
		if err := c.CreateFunction(name, n, flags, func(ctx sqlite.Context, args ...sqlite.Value) {
			if name == "ag_now" {
				if clock.IsZero() {
					*clock = time.Now().UTC()
				}
				ctx.ResultText(clock.Format(timestamp))
				return
			}
			if args[0].Type() == sqlite.NULL {
				ctx.ResultNull()
				return
			}
			s := args[0].Text()
			invalid := errors.New("invalid SQLite function argument")
			switch name {
			case "ag_set_time":
				us, err := strconv.ParseInt(s, 10, 64)
				if err != nil {
					ctx.ResultError(invalid)
					return
				}
				*clock = time.UnixMicro(us).UTC()
				ctx.ResultInt(1)
			case "ag_uuid_valid":
				ctx.ResultBool(validUUID(s))
			case "ag_date_valid", "ag_time_valid":
				format := timestamp
				if name == "ag_date_valid" {
					format = time.DateOnly
				}
				t, err := time.Parse(format, s)
				ctx.ResultBool(err == nil && t.Format(format) == s)
			case "ag_decimal_valid":
				_, ok := decimal(s, args[1].Int(), args[2].Int())
				ctx.ResultBool(ok)
			case "ag_decimal_cmp":
				if args[1].Type() == sqlite.NULL {
					ctx.ResultNull()
					return
				}
				a, ok := decimal(s, 28, lenFraction(s))
				b, ok2 := decimal(args[1].Text(), 28, lenFraction(args[1].Text()))
				if !ok || !ok2 {
					ctx.ResultError(invalid)
					return
				}
				ctx.ResultInt(a.Cmp(b))
			case "ag_json_valid":
				ctx.ResultBool(validJSON(s))
			case "ag_lower":
				ctx.ResultText(strings.ToLower(s))
			case "ag_md5_uuid":
				ctx.ResultText(uuid.UUID(md5.Sum([]byte(s))).String())
			case "ag_regex":
				re, err := regexp.Compile("(?i)" + s)
				if err != nil {
					ctx.ResultError(invalid)
					return
				}
				ctx.ResultBool(re.MatchString(args[1].Text()))
			case "ag_array_valid":
				a, ok := array(s)
				kind := args[1].Text()
				for _, v := range a {
					if v != nil {
						t := v.(string)
						ok = ok && (kind == "text" && !strings.ContainsRune(t, 0) || kind == "uuid" && validUUID(t))
					}
				}
				ctx.ResultBool(ok)
			case "ag_array_subset":
				a, ok := array(s)
				b, ok2 := array(args[1].Text())
				if !ok || !ok2 {
					ctx.ResultError(invalid)
					return
				}
				for _, v := range a {
					if v == nil || !slices.Contains(b, v) {
						ctx.ResultBool(false)
						return
					}
				}
				ctx.ResultBool(true)
			case "ag_array_position", "ag_array_contains":
				a, ok := array(s)
				if !ok {
					ctx.ResultError(invalid)
					return
				}
				var needle any
				if args[1].Type() != sqlite.NULL {
					needle = args[1].Text()
				}
				idx := slices.Index(a, needle)
				if name == "ag_array_position" {
					if idx < 0 {
						ctx.ResultNull()
					} else {
						ctx.ResultInt(idx + 1)
					}
				} else if len(a) > 0 && (needle == nil || idx < 0 && slices.Contains(a, nil)) {
					ctx.ResultNull()
				} else {
					ctx.ResultBool(idx >= 0)
				}
			}
		}); err != nil {
			return err
		}
	}
	return nil
}

func lenFraction(s string) int { _, f, _ := strings.Cut(s, "."); return len(f) }

func registerCollations(c *sqlite.Conn) error {
	if err := c.CreateCollation("ag_decimal", func(a, b []byte) int {
		x, ok := decimal(string(a), 28, lenFraction(string(a)))
		y, ok2 := decimal(string(b), 28, lenFraction(string(b)))
		switch {
		case ok && ok2:
			return x.Cmp(y)
		case ok:
			return -1
		case ok2:
			return 1
		default:
			return strings.Compare(string(a), string(b))
		}
	}); err != nil {
		return err
	}
	rank := func(s string) int {
		switch s {
		case "open_ai_chat_completions":
			return 0
		case "open_ai_responses":
			return 1
		case "open_ai_images":
			return 2
		}
		return 3
	}
	return c.CreateCollation("ag_api_format", func(a, b []byte) int {
		if d := rank(string(a)) - rank(string(b)); d != 0 {
			return d
		}
		return strings.Compare(string(a), string(b))
	})
}
