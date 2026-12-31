package ledger

import "testing"

type settlementModel struct {
	phase, frozen           string
	failures, confirmations int
	unconfirmed             bool
	dispatches              int
	settlementRows
}

type settlementRows struct {
	intent, fact            string
	receipts, debits, quota int
}

type settlementStep struct {
	action string
	to     settlementModel
}

func (s settlementModel) persist(digest string) (settlementModel, bool) {
	if s.failures > 0 && digest != s.frozen {
		return s, false
	}
	if s.intent != "open" {
		return s, s.fact == digest
	}
	s.intent, s.fact = "", digest
	if digest != "unknown" {
		s.receipts++
		s.debits++
		s.quota++
	}
	return s, true
}

func (s settlementModel) steps() []settlementStep {
	var steps []settlementStep
	add := func(action string, to settlementModel) {
		steps = append(steps, settlementStep{action, to})
	}
	restart := settlementModel{phase: "restarted", settlementRows: s.settlementRows, dispatches: s.dispatches}
	if restart.intent == "open" {
		restart.intent = "orphaned"
	}
	add("crash/Start", restart)

	if s.failures > 0 || s.phase == "confirmed" || s.phase == "restarted" || s.phase == "marked" {
		probe, ok := s.persist("changed")
		if ok {
			add("accepted conflict", probe)
		} else {
			add("reject conflict", probe)
		}
	}
	if s.failures > len(delays) {
		return steps
	}
	failed := s
	failed.failures++
	n := s
	switch s.phase {
	case "":
		n.phase = "denied"
		add("roll back admission", n)
		n.phase = "unknown admission"
		add("roll back admission unseen", n)
		n.phase, n.intent = "admit reply", "open"
		add("commit admission", n)
	case "admit reply":
		n.phase = "unknown admission"
		add("lose admission reply", n)
		n.phase = "ready"
		add("ack admission", n)
	case "ready":
		n.phase = "sent"
		n.dispatches++
		add("dispatch", n)
	case "sent":
		n.phase, n.frozen = "persist", "priced"
		add("freeze priced", n)
		n.frozen = "unknown"
		add("freeze unknown", n)
	case "persist":
		add("roll back Persist", failed)
		if s.intent == "open" {
			n.phase = "mark"
			add("permanent failure", n)
		}
		written, ok := s.persist(s.frozen)
		if ok {
			written.unconfirmed = s.intent == "open" || s.unconfirmed
			written.phase = "persist reply"
			add("commit Persist", written)
		} else {
			add("rejected original", s)
		}
	case "persist reply":
		failed.phase = "persist"
		add("lose Persist reply", failed)
		n.phase, n.failures = "confirmed", 0
		if s.unconfirmed {
			n.confirmations++
			n.unconfirmed = false
		}
		add("ack Persist", n)
	case "mark":
		add("roll back mark", failed)
		n.phase, n.intent = "mark reply", "reconcile"
		add("commit mark", n)
	case "mark reply":
		failed.phase = "mark"
		add("lose mark reply", failed)
		n.phase, n.failures = "marked", 0
		add("ack mark", n)
	case "confirmed", "restarted":
		if s.fact != "" {
			replay, ok := s.persist(s.fact)
			if ok {
				add("duplicate", replay)
			} else {
				add("rejected original", replay)
			}
		}
	}
	return steps
}

func (s settlementModel) violation(step settlementStep) string {
	n := step.to
	switch {
	case n.dispatches > 1 || n.dispatches != s.dispatches && (s.phase != "ready" || s.intent != "open"):
		return "dispatch without confirmed admission or upstream replay"
	case n.phase == "ready" && step.action != "ack admission":
		return "unconfirmed admission enabled dispatch"
	case step.action == "accepted conflict":
		return "accepted conflicting terminal"
	case step.action == "rejected original":
		return "rejected matching terminal"
	case s.frozen != "" && n.frozen != s.frozen && step.action != "crash/Start":
		return "changed frozen retry"
	case s.fact == "" && n.fact != "" && (step.action != "commit Persist" || s.intent != "open" || n.fact != s.frozen || s.dispatches != 1):
		return "fact without original terminal"
	case s.fact != "" && n.fact != s.fact:
		return "replaced immutable fact"
	case n.fact != "" && n.intent != "" || s.intent != "" && n.intent == "" && n.fact == "":
		return "intent not retired atomically"
	case n.receipts != n.debits || n.receipts != n.quota || n.receipts > 1 || (n.receipts == 1) != (n.fact == "priced"):
		return "receipt, debit or quota mismatch"
	case n.confirmations > s.confirmations && (n.fact == "" || step.action != "ack Persist"):
		return "confirmation without acknowledged fact"
	case (n.phase == "confirmed") != (n.confirmations == 1) || n.confirmations > 1:
		return "missing, false or duplicate confirmation"
	case n.failures > 1+len(delays):
		return "retry budget exceeded"
	case step.action == "crash/Start" && (n.intent == "open" || n.failures != 0 || n.frozen != "" || n.phase != "restarted"):
		return "recovered live intent or retry"
	case s.intent == "reconcile" && n.intent != s.intent || s.intent == "orphaned" && n.intent != s.intent:
		return "changed reconciliation evidence"
	}
	return ""
}

func TestSettlementModel(t *testing.T) {
	var initial settlementModel
	paths := map[settlementModel]string{initial: "initial"}
	queue := []settlementModel{initial}
	edges := 0
	for len(queue) > 0 {
		s := queue[0]
		queue = queue[1:]
		for _, step := range s.steps() {
			edges++
			path := paths[s] + " -> " + step.action
			if why := s.violation(step); why != "" {
				t.Fatalf("%s: %s\n%+v -> %+v", why, path, s, step.to)
			}
			if _, seen := paths[step.to]; !seen {
				paths[step.to] = path
				queue = append(queue, step.to)
			}
		}
	}
	t.Logf("fixed point: %d states, %d transitions", len(paths), edges)
}
