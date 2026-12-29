package routing

import "errors"

var ErrInputLimit = errors.New("max_decoded_input_bytes must cover proxy_body_bytes and websocket_message_bytes")

// Input accounts for one decoded body, not allocator capacity or transformed copies.
type Input struct {
	state *State
	held  int64
}

func (s *State) NewInput() *Input { return &Input{state: s} }

// Reserve raises the reservation to the total decoded length before append.
func (i *Input) Reserve(total int64) bool {
	s := i.state
	s.mu.Lock()
	defer s.mu.Unlock()
	return i.reserve(total)
}

func (i *Input) reserve(total int64) bool {
	return i.grow(total, true)
}

// ReservePrefix tracks a fragment that still fits in the fixed WS control
// buffer. If it doesn't fit the shared budget, drop the partial reservation;
// only Reserve may reject once the message is known to need shared space.
func (i *Input) ReservePrefix(total int64) {
	s := i.state
	s.mu.Lock()
	defer s.mu.Unlock()
	if !i.grow(total, false) && i.held > 0 {
		s.admission.InputBytes -= i.held
		i.held = 0
	}
}

func (i *Input) grow(total int64, reject bool) bool {
	if total < 0 || i.held < 0 {
		return false
	}
	if total <= i.held {
		return true
	}
	a := &i.state.admission
	if total-i.held > a.MaxInputBytes-a.InputBytes {
		if reject {
			a.RejectedInput++
		}
		return false
	}
	a.InputBytes += total - i.held
	i.held = total
	return true
}

func (i *Input) Release() {
	s := i.state
	s.mu.Lock()
	defer s.mu.Unlock()
	if i.held >= 0 {
		s.admission.InputBytes -= i.held
		i.held = -1
	}
}

func (s *State) inputLimit() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.admission.MaxInputBytes
}
