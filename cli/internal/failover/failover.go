// Package failover implements the NGP-FI uplink failover state machine
// (§6.2) as a pure function: Transition(state, event) -> (state, actions).
// No I/O, no hidden side effects, no clock reads — the event carries `At`.
// Probing, routing changes, and DTN toggling are Actions returned to the
// caller (the Phase 2 daemon), never performed here. (ADR-004)
package failover

import "time"

// Tier is an uplink priority tier, P1 highest priority.
type Tier int

const (
	P1 Tier = 1 // DePIN / shared community gateway, weight 100
	P2 Tier = 2 // TVWS / satellite / fiber POP, weight 80
	P3 Tier = 3 // Cellular failover, weight 50
	P4 Tier = 4 // deadmesh over LoRa, weight 10
)

// AllTiers in strict priority order.
var AllTiers = []Tier{P1, P2, P3, P4}

// Names for display/logs.
var TierNames = map[Tier]string{P1: "depin", P2: "tvws", P3: "cellular", P4: "lora"}

// ParseTier maps a tier name or number to a Tier.
func ParseTier(s string) (Tier, bool) {
	switch s {
	case "p1", "P1", "depin", "1":
		return P1, true
	case "p2", "P2", "tvws", "2":
		return P2, true
	case "p3", "P3", "cellular", "cell", "3":
		return P3, true
	case "p4", "P4", "lora", "deadmesh", "4":
		return P4, true
	}
	return 0, false
}

// Health of a tier as seen by the prober.
type Health int

const (
	Unknown Health = iota
	Up
	Down
)

// Override is a manual failover pin (R7): expires after 1h unless Sticky.
type Override struct {
	Tier      Tier
	ExpiresAt time.Time
	Sticky    bool
}

// State is the complete failover state. Maps are always non-nil in states
// produced by NewState/Transition.
type State struct {
	Active      Tier
	Health      map[Tier]Health
	FailCount   map[Tier]int // consecutive probe failures (R2: DOWN at 3)
	OKCount     map[Tier]int // consecutive probe successes (R4: UP at 5)
	DTNEnabled  bool
	Override    *Override
	Transitions int // number of active-path switches (R6 counter)
}

// NewState returns the initial state: P1 active, all tiers unknown.
func NewState() State {
	s := State{
		Active:     P1,
		Health:     map[Tier]Health{},
		FailCount:  map[Tier]int{},
		OKCount:    map[Tier]int{},
		DTNEnabled: false,
	}
	for _, t := range AllTiers {
		s.Health[t] = Unknown
	}
	return s
}

// Event kinds.
const (
	ProbeFail      = "probe-fail"      // R1/R2: one failed probe for Tier
	ProbeOK        = "probe-ok"        // R1/R4: one successful probe for Tier
	ManualFailover = "manual-failover" // R7: operator pins Tier
	Tick           = "tick"            // time passes; reaps expired overrides
)

// Event is one input to the state machine.
type Event struct {
	Kind string
	Tier Tier
	At   time.Time
}

// Action kinds returned by Transition.
const (
	ActionTierDown        = "tier-down"
	ActionTierRecovered   = "tier-recovered"
	ActionSwitchTo        = "switch-to"
	ActionDTNEnabled      = "dtn-enabled"
	ActionDTNDisabled     = "dtn-disabled"
	ActionOverrideSet     = "override-set"
	ActionOverrideExpired = "override-expired"
)

// Action is one side effect the caller must perform.
type Action struct {
	Kind   string `json:"kind"`
	Tier   Tier   `json:"tier,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// Thresholds from §6.2 (probe interval 30s is a daemon concern, not state).
const (
	DownThreshold = 3 // R2: DOWN after 3 consecutive failures
	UpThreshold   = 5 // R4: recover/preempt after 5 consecutive successes
)

// Transition applies one event and returns the new state plus actions.
// It never performs I/O and never reads the wall clock (use Event.At).
func Transition(s State, e Event) (State, []Action) {
	// Defensive copy: callers must not observe mutation of the input state.
	out := s.clone()
	var actions []Action

	switch e.Kind {
	case ProbeFail:
		t := e.Tier
		out.FailCount[t]++
		out.OKCount[t] = 0
		if out.Health[t] != Down && out.FailCount[t] >= DownThreshold {
			out.Health[t] = Down
			actions = append(actions, Action{Kind: ActionTierDown, Tier: t, Detail: "3 consecutive probe failures"})
		}
	case ProbeOK:
		t := e.Tier
		out.OKCount[t]++
		out.FailCount[t] = 0
		switch out.Health[t] {
		case Unknown:
			// First successful probe marks the tier usable immediately.
			out.Health[t] = Up
			actions = append(actions, Action{Kind: ActionTierRecovered, Tier: t, Detail: "first successful probe"})
		case Down:
			if out.OKCount[t] >= UpThreshold {
				out.Health[t] = Up
				actions = append(actions, Action{Kind: ActionTierRecovered, Tier: t, Detail: "5 consecutive successful probes"})
			}
		}
	case ManualFailover:
		ov := &Override{Tier: e.Tier, Sticky: false, ExpiresAt: e.At.Add(time.Hour)}
		out.Override = ov
		actions = append(actions, Action{Kind: ActionOverrideSet, Tier: e.Tier, Detail: "manual override, expires in 1h unless --sticky"})
	case Tick:
		if out.Override != nil && !out.Override.Sticky && !e.At.Before(out.Override.ExpiresAt) {
			expired := out.Override.Tier
			out.Override = nil
			actions = append(actions, Action{Kind: ActionOverrideExpired, Tier: expired, Detail: "manual override expired after 1h"})
		}
	}

	// Re-evaluate the active path (R3 strict priority, R7 override pin).
	want := pickActive(out)
	if want != out.Active {
		prev := out.Active
		out.Active = want
		out.Transitions++
		actions = append(actions, Action{Kind: ActionSwitchTo, Tier: want, Detail: tierSwitchDetail(prev, want)})
	}

	// R5: DTN queue is enabled exactly while on P4.
	wantDTN := out.Active == P4
	if wantDTN && !out.DTNEnabled {
		out.DTNEnabled = true
		actions = append(actions, Action{Kind: ActionDTNEnabled, Tier: P4, Detail: "entered P4 deadmesh; DTN queue enabled"})
	} else if !wantDTN && out.DTNEnabled {
		out.DTNEnabled = false
		actions = append(actions, Action{Kind: ActionDTNDisabled, Tier: out.Active, Detail: "left P4; DTN queue disabled"})
	}
	return out, actions
}

// pickActive returns the tier that should carry traffic right now.
func pickActive(s State) Tier {
	if s.Override != nil {
		return s.Override.Tier
	}
	// Highest-priority tier that is Up.
	for _, t := range AllTiers {
		if s.Health[t] == Up {
			return t
		}
	}
	// No tier confirmed Up: prefer an unprobed tier over a known-down one.
	for _, t := range AllTiers {
		if s.Health[t] == Unknown {
			return t
		}
	}
	// Everything is Down: stay on the last resort (P4 + DTN) rather than
	// blackholing; the prober keeps trying to recover higher tiers.
	return P4
}

func tierSwitchDetail(from, to Tier) string {
	if to < from {
		return "recovered to higher-priority tier"
	}
	return "failed over to lower-priority tier"
}

func (s State) clone() State {
	out := s
	out.Health = make(map[Tier]Health, len(s.Health))
	for k, v := range s.Health {
		out.Health[k] = v
	}
	out.FailCount = make(map[Tier]int, len(s.FailCount))
	for k, v := range s.FailCount {
		out.FailCount[k] = v
	}
	out.OKCount = make(map[Tier]int, len(s.OKCount))
	for k, v := range s.OKCount {
		out.OKCount[k] = v
	}
	if s.Override != nil {
		ov := *s.Override
		out.Override = &ov
	}
	return out
}
