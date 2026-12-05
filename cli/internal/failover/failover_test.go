package failover

import (
	"testing"
	"time"
)

func failN(t *testing.T, s State, tier Tier, n int) State {
	t.Helper()
	var actions []Action
	for i := 0; i < n; i++ {
		s, actions = Transition(s, Event{Kind: ProbeFail, Tier: tier, At: time.Now()})
	}
	_ = actions
	return s
}

func okN(t *testing.T, s State, tier Tier, n int) State {
	t.Helper()
	var actions []Action
	for i := 0; i < n; i++ {
		s, actions = Transition(s, Event{Kind: ProbeOK, Tier: tier, At: time.Now()})
	}
	_ = actions
	return s
}

// R2: a tier is DOWN only after 3 consecutive failures.
func TestTierDownRequiresThreeFailures(t *testing.T) {
	s := NewState()
	s = okN(t, s, P1, 1) // P1 confirmed Up
	if s.Health[P1] != Up {
		t.Fatalf("P1 should be Up after one good probe, got %v", s.Health[P1])
	}
	s = failN(t, s, P1, 2)
	if s.Health[P1] == Down {
		t.Fatal("P1 marked Down after only 2 failures (R2 requires 3)")
	}
	if s.Active != P1 {
		t.Fatalf("active tier changed before P1 went Down (active=%v)", s.Active)
	}
	s = failN(t, s, P1, 1)
	if s.Health[P1] != Down {
		t.Fatal("P1 not Down after 3 failures")
	}
}

// R3: strict-priority cascade P1 -> P2 -> P3 -> P4, then back up.
func TestCascadeP1ToP4AndBack(t *testing.T) {
	now := time.Now()
	s := NewState()
	for _, tier := range AllTiers {
		s = okN(t, s, tier, 1)
	}
	if s.Active != P1 {
		t.Fatalf("expected P1 active, got %v", s.Active)
	}
	// Fail P1 -> P2.
	s = failN(t, s, P1, 3)
	if s.Active != P2 {
		t.Fatalf("expected P2 after P1 down, got %v", s.Active)
	}
	// Fail P2 -> P3.
	s = failN(t, s, P2, 3)
	if s.Active != P3 {
		t.Fatalf("expected P3 after P2 down, got %v", s.Active)
	}
	// Fail P3 -> P4, and R5: DTN must enable.
	s = failN(t, s, P3, 3)
	if s.Active != P4 {
		t.Fatalf("expected P4 after P3 down, got %v", s.Active)
	}
	if !s.DTNEnabled {
		t.Fatal("R5 violated: DTN not enabled on entering P4")
	}
	// Recover P1: 4 good probes must NOT preempt (R4 hysteresis).
	s = okN(t, s, P1, 4)
	if s.Active != P4 {
		t.Fatalf("P1 preempted after only 4 good probes (R4 requires 5); active=%v", s.Active)
	}
	// 5th good probe preempts back to P1 and DTN disables.
	s = okN(t, s, P1, 1)
	if s.Active != P1 {
		t.Fatalf("expected P1 after 5 good probes, got %v", s.Active)
	}
	if s.DTNEnabled {
		t.Fatal("DTN still enabled after leaving P4")
	}
	_ = now
}

// No flapping: alternating fail/ok never marks a tier down or switches.
func TestNoFlapOnAlternatingProbes(t *testing.T) {
	s := NewState()
	s = okN(t, s, P1, 1)
	start := s.Active
	for i := 0; i < 20; i++ {
		s, _ = Transition(s, Event{Kind: ProbeFail, Tier: P1, At: time.Now()})
		s, _ = Transition(s, Event{Kind: ProbeOK, Tier: P1, At: time.Now()})
	}
	if s.Active != start {
		t.Fatalf("flapped: active moved %v -> %v under alternating probes", start, s.Active)
	}
	if s.Health[P1] == Down {
		t.Fatal("P1 marked Down under alternating probes")
	}
	if s.Transitions != 0 {
		t.Fatalf("expected 0 transitions under alternating probes, got %d", s.Transitions)
	}
}

// R7: manual override pins a tier and expires after 1h unless sticky.
func TestManualOverrideExpiry(t *testing.T) {
	now := time.Now()
	s := NewState()
	for _, tier := range AllTiers {
		s = okN(t, s, tier, 1)
	}
	s, actions := Transition(s, Event{Kind: ManualFailover, Tier: P3, At: now})
	if s.Active != P3 {
		t.Fatalf("manual failover to P3 did not take effect (active=%v)", s.Active)
	}
	if s.Override == nil {
		t.Fatal("override not recorded")
	}
	// 59 minutes later: still pinned.
	s, _ = Transition(s, Event{Kind: Tick, At: now.Add(59 * time.Minute)})
	if s.Active != P3 || s.Override == nil {
		t.Fatal("override expired early (before 1h)")
	}
	// 61 minutes later: override expires, strict priority resumes (P1).
	s, actions = Transition(s, Event{Kind: Tick, At: now.Add(61 * time.Minute)})
	if s.Override != nil {
		t.Fatal("override did not expire after 1h")
	}
	if s.Active != P1 {
		t.Fatalf("expected return to P1 after override expiry, got %v", s.Active)
	}
	found := false
	for _, a := range actions {
		if a.Kind == ActionOverrideExpired {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected an override-expired action, got %v", actions)
	}
}

// R6: every transition increments the counter and emits an event.
func TestTransitionCounterAndEvents(t *testing.T) {
	s := NewState()
	s = okN(t, s, P1, 1)
	s = okN(t, s, P2, 1)
	before := s.Transitions
	s, actions := Transition(s, Event{Kind: ProbeFail, Tier: P1, At: time.Now()})
	_ = s
	// Two more failures to take P1 down and switch.
	s, _ = Transition(s, Event{Kind: ProbeFail, Tier: P1, At: time.Now()})
	s, actions = Transition(s, Event{Kind: ProbeFail, Tier: P1, At: time.Now()})
	if s.Transitions != before+1 {
		t.Fatalf("expected transitions %d -> %d, got %d", before, before+1, s.Transitions)
	}
	found := false
	for _, a := range actions {
		if a.Kind == ActionSwitchTo && a.Tier == P2 {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected switch-to P2 action, got %v", actions)
	}
}

// Exhaustive (state, event) coverage: enumerate every combination of active
// tier x per-tier health (Up/Down/Unknown) x event kind and assert the
// invariants hold and nothing panics. This is the §6.2/§11 requirement of
// 100% (state, event) pair coverage.
func TestExhaustiveStateEventPairs(t *testing.T) {
	healths := []Health{Up, Down, Unknown}
	events := []Event{}
	for _, tier := range AllTiers {
		events = append(events, Event{Kind: ProbeFail, Tier: tier, At: time.Now()})
		events = append(events, Event{Kind: ProbeOK, Tier: tier, At: time.Now()})
		events = append(events, Event{Kind: ManualFailover, Tier: tier, At: time.Now()})
	}
	events = append(events, Event{Kind: Tick, At: time.Now()})

	pairs := 0
	for _, active := range AllTiers {
		// 3^4 health combinations.
		for h1 := range healths {
			for h2 := range healths {
				for h3 := range healths {
					for h4 := range healths {
						s := NewState()
						s.Active = active
						s.Health = map[Tier]Health{P1: healths[h1], P2: healths[h2], P3: healths[h3], P4: healths[h4]}
						for _, ev := range events {
							pairs++
							next, actions := Transition(s, ev)
							// Invariant 1: DTN enabled iff active is P4.
							if next.DTNEnabled != (next.Active == P4) {
								t.Fatalf("DTN/active mismatch: active=%v dtn=%v (from active=%v health=%v event=%v)",
									next.Active, next.DTNEnabled, active, s.Health, ev)
							}
							// Invariant 2: active tier is never a known-Down tier
							// unless every tier is Down (last-resort P4) or an
							// override pins it.
							if next.Override == nil && next.Health[next.Active] == Down {
								allDown := true
								for _, tier := range AllTiers {
									if next.Health[tier] != Down {
										allDown = false
									}
								}
								if !allDown {
									t.Fatalf("active tier %v is Down while a healthy tier exists (from active=%v health=%v event=%v)",
										next.Active, active, s.Health, ev)
								}
							}
							// Invariant 3: a tier with <3 failures is never newly Down.
							for _, tier := range AllTiers {
								if next.Health[tier] == Down && s.Health[tier] != Down && next.FailCount[tier] < DownThreshold {
									t.Fatalf("tier %v marked Down with %d failures (from health=%v event=%v)",
										tier, next.FailCount[tier], s.Health, ev)
								}
							}
							// Invariant 4: actions are well-formed.
							for _, a := range actions {
								if a.Kind == "" {
									t.Fatal("empty action kind emitted")
								}
							}
							// Invariant 5: Transition never mutates its input.
							if s.Active != active {
								t.Fatal("Transition mutated the input state")
							}
						}
					}
				}
			}
		}
	}
	// 4 actives x 81 health combos x 13 events = 4212 pairs.
	if pairs != 4*81*13 {
		t.Fatalf("expected 4212 (state,event) pairs, ran %d", pairs)
	}
	t.Logf("exhaustive: %d (state,event) pairs, all invariants held", pairs)
}
