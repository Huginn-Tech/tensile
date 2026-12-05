package rollup_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"testing"
	"time"

	"github.com/plsgiveup/fibre/fibre-sentinel/internal/probe"
	"github.com/plsgiveup/fibre/fibre-sentinel/observer/rollup"
	"github.com/plsgiveup/fibre/fibre-sentinel/observer/store"
)

// The heartbeat counts a day is rolled into are this observer's own, as the
// live reachability figures are: another vantage's copied rows for the same
// day, all failing here, leave probe_daily exactly as they found it.
func TestRollupCountsOnlyTheOwnVantagesHeartbeats(t *testing.T) {
	st := openStore(t)
	now := time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)
	day := time.Date(2026, 9, 5, 0, 0, 0, 0, time.UTC)
	for i := range 4 {
		at := day.Add(time.Duration(i) * 5 * time.Minute)
		for _, v := range []string{"ut-1", "de-1"} {
			up := v == "ut-1"
			m := probe.Measurement{Vantage: v, ValidatorAddress: "aa", ValidatorHost: "h:7980", ScheduledAt: at, StartedAt: at, Outcome: probe.OutcomeReachable}
			m.DNS.OK, m.TCP.OK, m.TLS.OK, m.Identity.OK = true, up, up, up
			if !up {
				m.Outcome = probe.OutcomeTCPRefused
			}
			raw, _ := json.Marshal(m)
			if _, err := st.InsertReachability(m, raw); err != nil {
				t.Fatal(err)
			}
		}
	}
	cfg := rollup.Config{RollupAfter: 14 * 24 * time.Hour, Vantage: "ut-1"}
	if _, err := rollup.Run(context.Background(), st, now, cfg); err != nil {
		t.Fatal(err)
	}
	var beats, up, ident int64
	if err := st.DB().QueryRow(`SELECT beats, beats_up, identity_up FROM probe_daily WHERE day = ? AND validator_address = 'aa'`,
		day.Format("2006-01-02")).Scan(&beats, &up, &ident); err != nil {
		t.Fatal(err)
	}
	if beats != 4 || up != 4 || ident != 4 {
		t.Fatalf("rolled beats %d up %d identity %d, want 4/4/4: another vantage's rows were counted", beats, up, ident)
	}
}

// insertBeat stores one heartbeat of validator a from vantage v at at, up
// (TLS with an endorsed certificate) or refused on TCP.
func insertBeat(t *testing.T, st *store.Store, v, a string, at time.Time, up bool) {
	t.Helper()
	m := probe.Measurement{Vantage: v, ValidatorAddress: a, ValidatorHost: "h:7980", ScheduledAt: at, StartedAt: at, Outcome: probe.OutcomeReachable}
	m.DNS.OK, m.TCP.OK, m.TLS.OK, m.Identity.OK = true, up, up, up
	if !up {
		m.Outcome = probe.OutcomeTCPRefused
	}
	raw, _ := json.Marshal(m)
	if _, err := st.InsertReachability(m, raw); err != nil {
		t.Fatal(err)
	}
}

// insertPlainBeat stores one heartbeat of validator a from vantage v at at
// whose TLS handshake failed with TCP connected and whose plaintext
// connection (app version 12) answered or not.
func insertPlainBeat(t *testing.T, st *store.Store, v, a string, at time.Time, answered bool) {
	t.Helper()
	m := probe.Measurement{Vantage: v, ValidatorAddress: a, ValidatorHost: "h:7980", ScheduledAt: at, StartedAt: at, Outcome: probe.OutcomeTLSFail}
	m.DNS.OK, m.TCP.OK = true, true
	m.Plaintext = &probe.PlaintextResult{Attempted: true, OK: answered}
	raw, _ := json.Marshal(m)
	if _, err := st.InsertReachability(m, raw); err != nil {
		t.Fatal(err)
	}
}

// A rolled day counts heartbeats as the API does (BeatRetried): a failed
// check its own vantage reached again within a minute, on the same day,
// counts as reached; one reached 61 s on, or only after midnight, does
// not. With no vantage set every vantage's rows are counted, and each
// vantage's failures are forgiven only by its own retries.
func TestRollupCountsARetryWithinAMinuteAsReached(t *testing.T) {
	now := time.Date(2026, 9, 25, 12, 0, 0, 0, time.UTC)
	day := time.Date(2026, 9, 5, 0, 0, 0, 0, time.UTC)
	rolled := func(st *store.Store, a string) [3]int64 {
		t.Helper()
		var c [3]int64
		if err := st.DB().QueryRow(`SELECT beats, beats_up, identity_up FROM probe_daily WHERE day = ? AND validator_address = ?`,
			day.Format("2006-01-02"), a).Scan(&c[0], &c[1], &c[2]); err != nil {
			t.Fatal(err)
		}
		return c
	}
	at := day.Add(5 * time.Minute)
	st := openStore(t)
	insertBeat(t, st, "ut-1", "aa", at, false)
	insertBeat(t, st, "ut-1", "aa", at.Add(6*time.Second), true)
	insertBeat(t, st, "ut-1", "bb", at, false)
	insertBeat(t, st, "ut-1", "bb", at.Add(61*time.Second), true)
	insertBeat(t, st, "ut-1", "cc", day.Add(24*time.Hour-20*time.Second), false)
	insertBeat(t, st, "ut-1", "cc", day.Add(24*time.Hour+10*time.Second), true)
	insertBeat(t, st, "de-1", "dd", at, false)
	insertBeat(t, st, "ut-1", "dd", at.Add(6*time.Second), true)
	// beats_up and identity_up are the TLS and certificate counts: a retry
	// answered in plaintext forgives nothing there (it is BeatAnswered's,
	// which the API's answered count reads, and probe_daily has no column
	// for it), and a check answered in plaintext is in neither.
	insertBeat(t, st, "ut-1", "gg", at, false)
	insertPlainBeat(t, st, "ut-1", "gg", at.Add(6*time.Second), true)
	if _, err := rollup.Run(context.Background(), st, now, rollup.Config{RollupAfter: 14 * 24 * time.Hour, Vantage: "ut-1"}); err != nil {
		t.Fatal(err)
	}
	for a, want := range map[string][3]int64{"aa": {2, 2, 2}, "bb": {2, 1, 1}, "cc": {1, 0, 0}, "dd": {1, 1, 1}, "gg": {2, 0, 0}} {
		if got := rolled(st, a); got != want {
			t.Errorf("%s: rolled beats/up/identity %v, want %v", a, got, want)
		}
	}

	all := openStore(t)
	insertBeat(t, all, "de-1", "ee", at, false)
	insertBeat(t, all, "ut-1", "ee", at.Add(6*time.Second), true)
	insertBeat(t, all, "de-1", "ff", at, false)
	insertBeat(t, all, "de-1", "ff", at.Add(6*time.Second), true)
	if _, err := rollup.Run(context.Background(), all, now, rollup.Config{RollupAfter: 14 * 24 * time.Hour}); err != nil {
		t.Fatal(err)
	}
	for a, want := range map[string][3]int64{"ee": {2, 1, 1}, "ff": {2, 2, 2}} {
		if got := rolled(all, a); got != want {
			t.Errorf("no vantage set, %s: rolled beats/up/identity %v, want %v", a, got, want)
		}
	}
}

// The last start a retry may have (BeatRetryBound) is a minute after the
// check, exact to the nanosecond across a second, a minute, an hour and a
// month, but never past the check's UTC day or the span's end; a start
// that is no time has none.
func TestBeatRetryBound(t *testing.T) {
	st := openStore(t)
	const far = "9999-12-31T23:59:59.999999999Z"
	for _, c := range []struct {
		at, end string
		want    sql.NullString
	}{
		{"2026-12-01T10:00:00.000000000Z", far, sql.NullString{String: "2026-12-01T10:01:00.000000000Z", Valid: true}},
		{"2026-12-01T10:00:59.999999999Z", far, sql.NullString{String: "2026-12-01T10:01:59.999999999Z", Valid: true}},
		{"2026-12-01T10:59:30.123456789Z", far, sql.NullString{String: "2026-12-01T11:00:30.123456789Z", Valid: true}},
		{"2026-02-28T23:59:30.000000000Z", far, sql.NullString{String: "2026-02-28T23:59:59.999999999Z", Valid: true}},
		{"2026-12-31T23:59:00.000000001Z", far, sql.NullString{String: "2026-12-31T23:59:59.999999999Z", Valid: true}},
		{"2026-12-01T10:00:00.000000000Z", "2026-12-01T10:00:20.000000000Z", sql.NullString{String: "2026-12-01T10:00:20.000000000Z", Valid: true}},
		{"2026-13-01T10:00:00.000000000Z", far, sql.NullString{}},
		{"2026-12-01T10:00:60.000000000Z", far, sql.NullString{}},
	} {
		var got sql.NullString
		if err := st.DB().QueryRow(`SELECT `+rollup.BeatRetryBound("?1", "?2"), c.at, c.end).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != c.want {
			t.Errorf("bound of %s (end %s): %v, want %v", c.at, c.end, got, c.want)
		}
	}
}
