package quickjs

import (
	"strings"
	"unicode/utf8"
)

// A later dictionary can hold a suffix of an earlier hook's output. ends maps
// emitted bytes to consumed source bytes; nil is the identity mapping.
type fragment struct {
	text, source string
	ends         []int
}

func plain(s string) fragment { return fragment{text: s, source: s} }

func (f fragment) consumed(n int) int {
	if n == 0 || f.ends == nil {
		return n
	}
	return f.ends[n-1]
}

func (f fragment) suffix(at int) fragment {
	if at == len(f.text) {
		return fragment{}
	}
	tail := plain(strings.Clone(f.text[at:]))
	if f.ends != nil {
		start := f.consumed(at)
		tail.source = strings.Clone(f.source[start:])
		tail.ends = make([]int, len(tail.text))
		for i, x := range f.ends[at:] {
			tail.ends[i] = x - start
		}
	}
	return tail
}

func (f fragment) prepend(prefix fragment) fragment {
	if prefix.text == "" {
		return f
	}
	if f.text == "" {
		return prefix
	}
	full := plain(prefix.text + f.text)
	if prefix.ends != nil || f.ends != nil {
		full.source = prefix.source + f.source
		full.ends = make([]int, len(full.text))
		for i := 0; i < len(prefix.text); i++ {
			full.ends[i] = prefix.consumed(i + 1)
		}
		for i := 0; i < len(f.text); i++ {
			full.ends[len(prefix.text)+i] = len(prefix.source) + f.consumed(i+1)
		}
	}
	return full
}

// JS may rewrite an entire chunk without supplying an edit list. Preserve
// matching edges and pair the changed runes in order, committing the remaining
// input with the last changed rune.
func (f fragment) rewrite(s string) fragment {
	if s == f.text {
		return f
	}
	if s == "" {
		return fragment{}
	}
	a, b := len(f.text), len(s)
	for a > 0 && b > 0 {
		x, m := utf8.DecodeLastRuneInString(f.text[:a])
		y, n := utf8.DecodeLastRuneInString(s[:b])
		if x != y {
			break
		}
		a -= m
		b -= n
	}
	out := fragment{text: s, source: f.source, ends: make([]int, len(s))}
	i := 0
	for j, r := range s {
		end := j + utf8.RuneLen(r)
		switch {
		case j >= b:
			i = a + end - b
		case end == b:
			i = a
		case i < a:
			_, n := utf8.DecodeRuneInString(f.text[i:a])
			i += n
		}
		for k := j; k < end; k++ {
			out.ends[k] = f.consumed(i)
		}
	}
	return out
}
