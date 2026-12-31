package routing

import "time"

type Session struct {
	subject                            [32]byte
	route                              [2]string
	target                             Identity
	keySince, targetSince, bridgeSince uint64
}

func SessionFor(k *Key, c *Candidate) Session {
	return Session{subject: k.lookup, route: c.route, target: c.Identity(), keySince: k.since, targetSince: c.since}
}

func BridgeSessionFor(k *Key, c *Candidate) Session {
	v := SessionFor(k, c)
	v.bridgeSince = c.bridgeSince
	return v
}
func (s *Snapshot) AcceptsSubject(v Session) bool {
	if s == nil || s.Generation == 0 {
		return v.keySince == 0
	}
	k := s.keys[v.subject]
	return k != nil && k.since == v.keySince && (k.Expires.IsZero() || time.Now().Before(k.Expires))
}
func (s *Snapshot) Accepts(v Session) bool {
	_, ok := s.SessionExpiry(v)
	return ok
}

// SessionExpiry returns the earliest known authentication deadline, or zero if unbounded.
func (s *Snapshot) SessionExpiry(v Session) (time.Time, bool) {
	if !s.AcceptsSubject(v) {
		return time.Time{}, false
	}
	if s == nil || s.Generation == 0 {
		return time.Time{}, true
	}
	k := s.keys[v.subject]
	if r := s.Routes[v.route]; r != nil {
		for _, c := range r.Candidates {
			if v.bridgeSince != 0 && v.bridgeSince != c.bridgeSince {
				continue
			}
			if c.Identity() == v.target && c.since == v.targetSince && k.Permits(c) && (c.TokenExpiry.IsZero() || time.Now().Before(c.TokenExpiry)) {
				if k.Expires.IsZero() || !c.TokenExpiry.IsZero() && c.TokenExpiry.Before(k.Expires) {
					return c.TokenExpiry, true
				}
				return k.Expires, true
			}
		}
	}
	return time.Time{}, false
}

type targetKey struct {
	route    [2]string
	identity Identity
}

func (s *Snapshot) sessions(previous *Snapshot) {
	for _, k := range s.keys {
		k.since = s.Generation
		if previous != nil {
			old := previous.Resolve(k)
			if old != nil && old.scope == k.scope {
				k.since = old.since
			}
		}
	}
	s.targets = make(map[targetKey]*Candidate)
	for key, r := range s.Routes {
		for _, c := range r.Candidates {
			c.Generation = s.Generation
			c.route = key
			c.since = s.Generation
			c.bridgeSince = s.Generation
			id := targetKey{key, c.Identity()}
			s.targets[id] = c
			if previous != nil {
				prior := previous.Routes[key]
				old := previous.targets[id]
				if prior != nil && old != nil && prior.Rule == r.Rule && prior.ModelID == r.ModelID && c.sameTarget(old) && (old.TokenExpiry.IsZero() || time.Now().Before(old.TokenExpiry)) {
					c.since = old.since
					if c.ResponsesContinuation == old.ResponsesContinuation {
						c.bridgeSince = old.bridgeSince
					}
				}
			}
		}
	}
}
