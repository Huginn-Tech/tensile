package probe

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// The reasons a certificate failure has on a row without the plaintext
// field, which takes no wording from it. (The mismatch reason's last clause
// said "no client can download from this endpoint" until 2026-12-05; rows
// stored before keep their own text.)
const (
	reasonMismatchToday = "TLS certificate is not endorsed by this validator's consensus key; a client that connects over TLS refuses this endpoint"
	reasonExpiredToday  = "certificate is endorsed by the right consensus key but its signed validity window has lapsed"
)

// A certificate failure's reason is chosen from the row's own plaintext
// field: not tried (every row before app version 12), tried and not
// answered, tried and answered. The class is the certificate's in all three.
func TestPlaintextClassify_IdentityReasons(t *testing.T) {
	for _, c := range []struct {
		name      string
		stale     bool
		tried, ok bool
		class     Classification
		reason    string
	}{
		{"not tried, another key", false, false, false, ClassIdentityMismatch, reasonMismatchToday},
		{"not tried, lapsed", true, false, false, ClassIdentityExpired, reasonExpiredToday},
		{"not answered, another key", false, true, false, ClassIdentityMismatch,
			"TLS certificate is not endorsed by this validator's consensus key, and the endpoint did not answer in plaintext"},
		{"not answered, lapsed", true, true, false, ClassIdentityExpired,
			"certificate is endorsed by the right consensus key but its signed validity window has lapsed, and the endpoint did not answer in plaintext"},
		{"answered, another key", false, true, true, ClassIdentityMismatch,
			"TLS certificate is not endorsed by this validator's consensus key; the endpoint answered in plaintext"},
		{"answered, lapsed", true, true, true, ClassIdentityExpired,
			"certificate is endorsed by the right consensus key but its signed validity window has lapsed; the endpoint answered in plaintext"},
	} {
		for _, ph := range []Phase{PhaseInWindow, PhaseGrace, PhasePost} {
			for _, assigned := range []bool{true, false} {
				cls, reason := Classify(Evidence{Assigned: assigned, Attested: assigned, Phase: ph, Outcome: OutcomeIdentityFail,
					IdentityStale: c.stale, PlaintextTried: c.tried, PlaintextOK: c.ok})
				if cls != c.class || reason != c.reason {
					t.Errorf("%s (%s, assigned %v): %s %q, want %s %q", c.name, ph, assigned, cls, reason, c.class, c.reason)
				}
			}
		}
	}
}

// The three reasons that say how the endpoint was reached say "in
// plaintext" on a row whose plaintext connection answered, and are today's
// on every other row. The rest of each sentence does not change.
func TestPlaintextClassify_ReachedInPlaintext(t *testing.T) {
	const overTLS, inClear = "endpoint reached and identity verified; ", "endpoint reached in plaintext; "
	for _, o := range []Outcome{OutcomeServerError, OutcomeMalformedShard, OutcomeThrottled} {
		ev := Evidence{Assigned: true, Attested: true, Phase: PhaseInWindow, Outcome: o}
		cls, today := Classify(ev)
		if !strings.HasPrefix(today, overTLS) {
			t.Fatalf("%s: today's reason %q does not open with %q", o, today, overTLS)
		}
		ev.PlaintextTried, ev.PlaintextOK = true, true
		gotCls, got := Classify(ev)
		if want := inClear + strings.TrimPrefix(today, overTLS); gotCls != cls || got != want {
			t.Errorf("%s over plaintext: %s %q, want %s %q", o, gotCls, got, cls, want)
		}
		ev.PlaintextOK = false
		if gotCls, got := Classify(ev); gotCls != cls || got != today {
			t.Errorf("%s with a plaintext connection that did not answer: %s %q, want today's %q", o, gotCls, got, today)
		}
	}
}

// The plaintext fields choose between wordings and never the class: over
// the whole evidence space the class with them is the class without them,
// and the reason moves only where it says how the endpoint was reached.
func TestPlaintextClassify_TheClassNeverMoves(t *testing.T) {
	bools := []bool{false, true}
	for _, o := range AllOutcomes {
		for _, ph := range []Phase{PhaseInWindow, PhaseGrace, PhasePost} {
			for _, assigned := range bools {
				for _, attested := range bools {
					for _, stale := range bools {
						for _, verified := range bools {
							for _, pinStale := range bools {
								base := Evidence{Assigned: assigned, Attested: attested, Phase: ph, Outcome: o,
									IdentityStale: stale, CommitmentVerified: verified, PinStale: pinStale}
								cls, reason := Classify(base)
								for _, answered := range bools {
									ev := base
									ev.PlaintextTried, ev.PlaintextOK = true, answered
									gotCls, got := Classify(ev)
									if gotCls != cls {
										t.Fatalf("%+v: class %s, without the plaintext fields %s", ev, gotCls, cls)
									}
									worded := o == OutcomeIdentityFail ||
										(answered && (o == OutcomeServerError || o == OutcomeMalformedShard || o == OutcomeThrottled))
									if !worded && got != reason {
										t.Fatalf("%+v: reason %q, without the plaintext fields %q", ev, got, reason)
									}
									if o == OutcomeIdentityFail && got == reason {
										t.Fatalf("%+v: the reason does not say what the plaintext connection did: %q", ev, got)
									}
								}
							}
						}
					}
				}
			}
		}
	}
}

// Evidence built without the fields, as every caller before app version 12
// builds it, gives today's literals.
func TestPlaintextClassify_WithoutTheFieldsNothingMoves(t *testing.T) {
	for _, c := range []struct {
		ev   Evidence
		want string
	}{
		{Evidence{Assigned: true, Attested: true, Phase: PhaseInWindow, Outcome: OutcomeIdentityFail}, reasonMismatchToday},
		{Evidence{Assigned: true, Attested: true, Phase: PhaseInWindow, Outcome: OutcomeIdentityFail, IdentityStale: true}, reasonExpiredToday},
		{Evidence{Assigned: true, Attested: true, Phase: PhaseInWindow, Outcome: OutcomeServerError},
			"endpoint reached and identity verified; the server answered with an application error instead of the shard, which from one probe is not distinguishable from a transient fault"},
		{Evidence{Assigned: true, Attested: true, Phase: PhaseInWindow, Outcome: OutcomeMalformedShard},
			"endpoint reached and identity verified; the server answered with something that is no shard of this blob (empty, unparseable, or over the receive bound of the largest shard of this blob any validator can hold, a tenth to spare and a mebibyte at least)"},
		{Evidence{Assigned: true, Attested: true, Phase: PhaseInWindow, Outcome: OutcomeThrottled},
			"endpoint reached and identity verified; the server refused the download at its own limit (ResourceExhausted), which says nothing about the shard"},
	} {
		if _, got := Classify(c.ev); got != c.want {
			t.Errorf("%s: reason %q, want %q", c.ev.Outcome, got, c.want)
		}
	}
}

// A stored row re-derives to the class and reason it was written with, from
// its own plaintext field alone: recompute needs nothing from the chain.
func TestPlaintextRecompute_ReasonFromTheRowsOwnField(t *testing.T) {
	at := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	notAnswered := func() *PlaintextResult { return &PlaintextResult{Attempted: true, DurationMS: 4, Error: "EOF"} }
	answered := func() *PlaintextResult { return &PlaintextResult{Attempted: true, OK: true, DurationMS: 4} }
	for _, c := range []struct {
		o     Outcome
		stale bool
		pt    *PlaintextResult
	}{
		{OutcomeIdentityFail, false, nil},
		{OutcomeIdentityFail, true, nil},
		{OutcomeIdentityFail, false, notAnswered()},
		{OutcomeIdentityFail, true, notAnswered()},
		{OutcomeIdentityFail, false, answered()},
		{OutcomeIdentityFail, true, answered()},
		{OutcomeTLSFail, false, notAnswered()},
		{OutcomeServerError, false, nil},
		{OutcomeServerError, false, answered()},
		{OutcomeMalformedShard, false, answered()},
		{OutcomeThrottled, false, answered()},
		{OutcomeNotFound, false, answered()},
		{OutcomeServedOK, false, answered()},
	} {
		m := Measurement{SchemaVersion: MeasurementSchemaVersion, Assigned: true, Attested: true,
			StartedAt: at, FinishedAt: at.Add(time.Second), MustServeUntil: at.Add(time.Hour), Phase: PhaseInWindow}
		m.Outcome, m.Identity.Stale, m.Plaintext = c.o, c.stale, c.pt
		m.Download.CommitmentVerified = c.o == OutcomeServedOK
		classifyRow(&m)
		r := m.Recompute(0)
		if r.Phase != m.Phase || r.Classification != m.Classification || r.Reason != m.ClassificationReason {
			t.Errorf("%s (stale %v, plaintext %+v): recomputed %s %s %q, the row has %s %s %q",
				c.o, c.stale, c.pt, r.Phase, r.Classification, r.Reason, m.Phase, m.Classification, m.ClassificationReason)
		}
		// and the same after a trip through the record
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		var back Measurement
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Fatal(err)
		}
		if r := back.Recompute(0); r.Classification != m.Classification || r.Reason != m.ClassificationReason {
			t.Errorf("%s (stale %v, plaintext %+v): read back and recomputed %s %q, the row has %s %q",
				c.o, c.stale, c.pt, r.Classification, r.Reason, m.Classification, m.ClassificationReason)
		}
		if has := strings.Contains(string(raw), `"plaintext":`); has != (c.pt != nil) {
			t.Errorf("%s: the record carries the plaintext field: %v, the row has one: %v", c.o, has, c.pt != nil)
		}
	}
}

// An answer is the endpoint's, and so every waiting attempt's, only when no
// blob was asked for: a row whose plaintext connection answered is about its
// blob, whatever its certificate showed.
func TestPlaintextShareable(t *testing.T) {
	m := Measurement{Outcome: OutcomeIdentityFail, Classification: ClassIdentityMismatch}
	if !shareable(m) {
		t.Fatal("a certificate failure is not shareable")
	}
	m.Plaintext = &PlaintextResult{Attempted: true, Error: "EOF"}
	if !shareable(m) {
		t.Error("a certificate failure whose plaintext connection did not answer is not shareable")
	}
	for _, o := range []Outcome{OutcomeNotFound, OutcomeServerError, OutcomeRPCUnavailable, OutcomeRPCTimeout} {
		m := Measurement{Outcome: o, Plaintext: &PlaintextResult{Attempted: true, OK: true}}
		classifyRow(&m)
		if shareable(m) {
			t.Errorf("%s over plaintext is shareable: a blob was asked for", o)
		}
	}
}
