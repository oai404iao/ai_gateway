package ws

import "cmp"

type interruptState uint8

const (
	invalidInterrupt interruptState = iota
	noInterrupt
	interruptSent
	acceptedFirst
	rejectedFirst
	completedFirst
	interruptedFirst
	interruptConfirmed
	interruptFailed
	completionConfirmed
	completionUnconfirmed
)

var interruptTransitions = [...]struct {
	accept, reject, complete, interrupt, close interruptState
	terminal                                   string
	reuse                                      bool
}{
	noInterrupt:           {complete: noInterrupt, interrupt: interruptFailed, reuse: true},
	interruptSent:         {accept: acceptedFirst, reject: rejectedFirst, complete: completedFirst, interrupt: interruptedFirst},
	acceptedFirst:         {complete: completionUnconfirmed, interrupt: interruptConfirmed},
	rejectedFirst:         {complete: completionConfirmed, interrupt: interruptFailed},
	completedFirst:        {accept: completionUnconfirmed, reject: completionConfirmed, close: completionUnconfirmed},
	interruptedFirst:      {accept: interruptConfirmed, reject: interruptFailed, close: interruptFailed},
	interruptConfirmed:    {terminal: "interrupted", reuse: true},
	interruptFailed:       {terminal: "failed"},
	completionConfirmed:   {reuse: true},
	completionUnconfirmed: {},
}

func (s interruptState) waitingAck() bool {
	return interruptTransitions[s].close != invalidInterrupt
}

func (s interruptState) end(observed string) string {
	if s.waitingAck() {
		return interruptTransitions[s].close.terminal(observed)
	}
	return observed
}

func (s interruptState) reusable() bool {
	return interruptTransitions[s].reuse
}

func (s interruptState) advance(v signal, created, terminal string) interruptState {
	requiresID := v.ack || terminal != "" && v.completion()
	if s != noInterrupt && v.id != created && (v.id != "" || requiresID) {
		return invalidInterrupt
	}
	switch {
	case v.ack:
		if v.kind == "response.interrupt.accepted" {
			return interruptTransitions[s].accept
		}
		return interruptTransitions[s].reject
	case s.waitingAck():
		if !v.metadata {
			return invalidInterrupt
		}
	case terminal == "completed" || terminal == "interrupted":
		// Codex reports an interrupted response.incomplete as a completion.
		if v.kind == "response.incomplete" || terminal == "interrupted" && (s == interruptSent || s == acceptedFirst) {
			return interruptTransitions[s].interrupt
		}
		return interruptTransitions[s].complete
	}
	return s
}

func (v signal) completion() bool {
	switch v.kind {
	case "response.completed", "response.failed", "response.incomplete", "response.cancelled":
		return true
	}
	return false
}

func (s interruptState) terminal(observed string) string {
	return cmp.Or(interruptTransitions[s].terminal, observed)
}
