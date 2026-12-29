package maintenance

import (
	"errors"
	"strings"
)

type IdentityCandidate struct{ User, Email *string }

// IdentityMatch considers only live rows for the same provider and account.
// An exact user key wins; a partial identity needs a unique email match.
func IdentityMatch(user, email *string, candidates []IdentityCandidate) (int, error) {
	exact, partial := -1, -1
	ambiguous, missing := false, false
	for i, c := range candidates {
		if user == nil && c.User == nil || user != nil && c.User != nil && *user == *c.User {
			if exact >= 0 {
				return -1, errors.New("duplicate OAuth identity")
			}
			exact = i
			continue
		}
		if user != nil && c.User != nil {
			continue
		}
		missing = true
		if email != nil && *email != "" && c.Email != nil && strings.EqualFold(*email, *c.Email) {
			ambiguous = partial >= 0
			partial = i
		}
	}
	if exact >= 0 {
		return exact, nil
	}
	if ambiguous || missing && partial < 0 {
		return -1, errors.New("ambiguous OAuth identity")
	}
	return partial, nil
}
