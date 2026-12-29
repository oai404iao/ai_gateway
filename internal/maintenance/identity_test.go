package maintenance

import "testing"

func TestIdentityMatch(t *testing.T) {
	user, email, other := "alice", "alice@example.test", "other@example.test"
	rows := []IdentityCandidate{{User: &user, Email: &email}, {}}
	if i, err := IdentityMatch(nil, &email, rows); err != nil || i != 1 {
		t.Fatalf("exact account key: %d %v", i, err)
	}
	if i, err := IdentityMatch(nil, &email, rows[:1]); err != nil || i != 0 {
		t.Fatalf("partial identity: %d %v", i, err)
	}
	if _, err := IdentityMatch(nil, &other, rows[:1]); err == nil {
		t.Fatal("mismatched email")
	}
	rows = append(rows[:1], IdentityCandidate{User: &other, Email: &email})
	if _, err := IdentityMatch(nil, &email, rows); err == nil {
		t.Fatal("ambiguous email")
	}
}
