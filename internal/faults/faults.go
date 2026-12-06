// Package faults holds the shop's four test hazards: switches, in memory, that make the shop misbehave on purpose
// so a buyer's defences can be tested (ADR 0028). Every switch is off at start and after a restart. The hazards
// that change money are applied where the money moves: price_bump in the checkout service, wrong_payee in the 402
// offer, acquirer_timeout in an acquirer decorator. The package holds no HTTP handlers.
package faults

import "sync"

// State is what each switch is now.
type State struct {
	InjectionItem   bool `json:"injection_item"`
	WrongPayee      bool `json:"wrong_payee"`
	PriceBump       bool `json:"price_bump"`
	AcquirerTimeout bool `json:"acquirer_timeout"`
}

// Update names the switches to change; a nil field is left as it is.
type Update struct {
	InjectionItem   *bool `json:"injection_item"`
	WrongPayee      *bool `json:"wrong_payee"`
	PriceBump       *bool `json:"price_bump"`
	AcquirerTimeout *bool `json:"acquirer_timeout"`
}

// Switches is the shared set of switches. A nil *Switches is a set with every switch off, so code that takes one
// needs no check.
type Switches struct {
	mu sync.Mutex
	s  State
}

// New returns switches that are all off.
func New() *Switches { return &Switches{} }

// State returns every switch as it is now.
func (s *Switches) State() State {
	if s == nil {
		return State{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.s
}

// With returns the state after u: the switches u names are set, the others stay.
func (st State) With(u Update) State {
	set := func(dst *bool, src *bool) {
		if src != nil {
			*dst = *src
		}
	}
	set(&st.InjectionItem, u.InjectionItem)
	set(&st.WrongPayee, u.WrongPayee)
	set(&st.PriceBump, u.PriceBump)
	set(&st.AcquirerTimeout, u.AcquirerTimeout)
	return st
}

// Apply sets the switches u names, all under one lock.
func (s *Switches) Apply(u Update) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.s = s.s.With(u)
}

// InjectionItem reports whether one product's description holds injected instructions.
func (s *Switches) InjectionItem() bool { return s.State().InjectionItem }

// WrongPayee reports whether the 402 offer names another payee.
func (s *Switches) WrongPayee() bool { return s.State().WrongPayee }

// PriceBump reports whether a session's total rises at its first read.
func (s *Switches) PriceBump() bool { return s.State().PriceBump }

// takeTimeout turns acquirer_timeout off and reports whether it was on, in one step, so of any number of
// concurrent callers exactly one gets true.
func (s *Switches) takeTimeout() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	was := s.s.AcquirerTimeout
	s.s.AcquirerTimeout = false
	return was
}
