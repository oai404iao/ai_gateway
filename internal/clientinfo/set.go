package clientinfo

import (
	"encoding/json"
	"errors"
	"slices"
)

// Set is a channel's client policy. The zero value is unrestricted, even
// when client signals conflict; an explicit list of all kinds is not.
type Set struct{ bits uint16 }

func ParseSet(raw []byte) (Set, error) {
	var clients []Kind
	if err := json.Unmarshal(raw, &clients); err != nil || clients == nil {
		return Set{}, errors.New("expected an array of clients")
	}
	var s Set
	for _, k := range clients {
		i := slices.Index(Kinds(), k)
		if i < 0 || s.bits&(1<<i) != 0 {
			return Set{}, errors.New("unknown or duplicate client")
		}
		s.bits |= 1 << i
	}
	return s, nil
}

func (s Set) Allows(kind Kind, conflict bool) bool {
	if s.bits == 0 {
		return true
	}
	i := slices.Index(Kinds(), kind)
	return !conflict && i >= 0 && s.bits&(1<<i) != 0
}

func (s Set) List() []Kind {
	list := []Kind{}
	for i, k := range Kinds() {
		if s.bits&(1<<i) != 0 {
			list = append(list, k)
		}
	}
	return list
}

func (s Set) MarshalJSON() ([]byte, error) { return json.Marshal(s.List()) }
