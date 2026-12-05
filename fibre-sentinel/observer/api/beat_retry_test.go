package api_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/plsgiveup/fibre/fibre-sentinel/observer/api"
	"github.com/plsgiveup/fibre/fibre-sentinel/observer/store"
)

// beatAt stores one heartbeat of addr's host from vantage, started at at,
// with each layer's result and the outcome as given: what the retry rule
// (rollup.BeatRetried) tells apart, which beat cannot say.
func (f *vantageFixture) beatAt(vantage, addr, host string, at time.Time, tcp, tls, ident bool, outcome string) {
	f.t.Helper()
	b := func(ok bool) int {
		if ok {
			return 1
		}
		return 0
	}
	ts := store.TS(at)
	if _, err := f.st.DB().Exec(`INSERT INTO reachability (dedupe_key, vantage, validator_address, validator_host, height, scheduled_at, started_at,
		dns_ok, tcp_ok, tcp_ms, tls_ok, tls_ms, identity_ok, identity_reason, outcome, raw_error, total_duration_ms, raw_json)
		VALUES (?, ?, ?, ?, 1, ?, ?, 1, ?, 10, ?, 20, ?, '', ?, '', 30, '{}')`,
		vantage+"|"+addr+"|"+ts+"|"+host+"|"+outcome, vantage, addr, host, ts, ts, b(tcp), b(tls), b(ident), outcome); err != nil {
		f.t.Fatal(err)
	}
}

// failed is a check that timed out on TCP; reached one that completed TLS
// with an endorsed certificate.
// plainAt stores a heartbeat whose TLS handshake failed with TCP connected
// and that opened its one plaintext connection (app version 12): answered
// says whether the endpoint answered on it (plaintext_ok).
func (f *vantageFixture) plainAt(vantage, addr, host string, at time.Time, answered bool) {
	f.t.Helper()
	ok := 0
	if answered {
		ok = 1
	}
	ts := store.TS(at)
	if _, err := f.st.DB().Exec(`INSERT INTO reachability (dedupe_key, vantage, validator_address, validator_host, height, scheduled_at, started_at,
		dns_ok, tcp_ok, tcp_ms, tls_ok, tls_ms, identity_ok, identity_reason, outcome, raw_error, total_duration_ms, raw_json, plaintext_ok)
		VALUES (?, ?, ?, ?, 1, ?, ?, 1, 1, 10, 0, 20, 0, '', 'TLS_HANDSHAKE_FAIL', '', 30, '{}', ?)`,
		vantage+"|"+addr+"|"+ts+"|"+host+"|plain", vantage, addr, host, ts, ts, ok); err != nil {
		f.t.Fatal(err)
	}
}

func (f *vantageFixture) failed(vantage, addr, host string, at time.Time) {
	f.t.Helper()
	f.beatAt(vantage, addr, host, at, false, false, false, "TCP_TIMEOUT")
}

func (f *vantageFixture) reached(vantage, addr, host string, at time.Time) {
	f.t.Helper()
	f.beatAt(vantage, addr, host, at, true, true, true, "REACHABLE")
}

type beatRow struct {
	Address         string  `json:"address"`
	Reachability    rateOf  `json:"reachability_window"`
	IdentityValid   rateOf  `json:"identity_rate_window"`
	LastUnreachable *string `json:"last_unreachable_at"`
}

// beatRows is every validator row of the window by address, as the
// snapshot keeps it.
func beatRows(t *testing.T, st *store.Store, window string, asOf time.Time) map[string]beatRow {
	t.Helper()
	var body struct {
		Rows []beatRow `json:"validators"`
	}
	rowsOf(t, st, "ut-1", window, asOf, &body)
	out := map[string]beatRow{}
	for _, r := range body.Rows {
		out[r.Address] = r
	}
	return out
}

// A failed check this observer reached again within a minute, on the same
// host and the same UTC day, counts as reached: the heartbeat tries a down
// endpoint again every half minute, and the try that reaches it stands in
// for the endpoint's next round, so the share of checks keeps its
// denominator and loses a passing failure on this observer's own path. A
// try a nanosecond past the minute, at the same instant, of another host,
// from another vantage, that was the observer's own fault, or that did not
// get the validator's certificate forgives nothing; a failed certificate
// check reached in full counts as reached in both rates. The newest
// unreachable check skips a forgiven one, and every figure agrees between
// the validator's page, the list's rows and the 7d window.
func TestARetryWithinAMinuteCountsTheCheckAsReached(t *testing.T) {
	f := newVantageFixture(t)
	const host, other = "h:7980", "h2:7980"
	// a whole hour, so that no case crosses a UTC midnight, and well inside
	// the last day
	base := f.now.Add(-2 * time.Hour).Truncate(time.Hour)
	type want struct {
		reach, ident rateOf
		lastDown     time.Time // zero: none
	}
	cases := []struct {
		name string
		addr string
		rows func(addr string)
		want want
	}{
		{"retry 6 s later", "00000000000000000000000000000000000000b1", func(a string) {
			f.failed("ut-1", a, host, base)
			f.reached("ut-1", a, host, base.Add(6*time.Second))
		}, want{rateOf{2, 2}, rateOf{2, 2}, time.Time{}}},
		{"retry exactly a minute later", "00000000000000000000000000000000000000b2", func(a string) {
			f.failed("ut-1", a, host, base)
			f.reached("ut-1", a, host, base.Add(time.Minute))
		}, want{rateOf{2, 2}, rateOf{2, 2}, time.Time{}}},
		{"retry a nanosecond past the minute", "00000000000000000000000000000000000000b3", func(a string) {
			f.failed("ut-1", a, host, base)
			f.reached("ut-1", a, host, base.Add(time.Minute+time.Nanosecond))
		}, want{rateOf{1, 2}, rateOf{1, 1}, base}},
		{"a minute to the nanosecond, across a second", "00000000000000000000000000000000000000b4", func(a string) {
			at := base.Add(59*time.Second + 999700*time.Microsecond)
			f.failed("ut-1", a, host, at)
			f.reached("ut-1", a, host, at.Add(time.Minute))
		}, want{rateOf{2, 2}, rateOf{2, 2}, time.Time{}}},
		{"a nanosecond past that", "00000000000000000000000000000000000000b5", func(a string) {
			at := base.Add(59*time.Second + 999700*time.Microsecond)
			f.failed("ut-1", a, host, at)
			f.reached("ut-1", a, host, at.Add(time.Minute+time.Nanosecond))
		}, want{rateOf{1, 2}, rateOf{1, 1}, base.Add(59*time.Second + 999700*time.Microsecond)}},
		{"reached at the same instant", "00000000000000000000000000000000000000b6", func(a string) {
			f.failed("ut-1", a, host, base)
			f.reached("ut-1", a, host, base)
		}, want{rateOf{1, 2}, rateOf{1, 1}, base}},
		{"retry of another host", "00000000000000000000000000000000000000b7", func(a string) {
			f.failed("ut-1", a, host, base)
			f.reached("ut-1", a, other, base.Add(6*time.Second))
		}, want{rateOf{1, 2}, rateOf{1, 1}, base}},
		{"reached from another vantage", "00000000000000000000000000000000000000b8", func(a string) {
			f.failed("ut-1", a, host, base)
			f.reached("de-1", a, host, base.Add(6*time.Second))
		}, want{rateOf{0, 1}, rateOf{0, 0}, base}},
		{"retry that was the observer's own fault", "00000000000000000000000000000000000000b9", func(a string) {
			f.failed("ut-1", a, host, base)
			f.beatAt("ut-1", a, host, base.Add(6*time.Second), true, true, true, "PROBE_ERROR")
		}, want{rateOf{0, 1}, rateOf{0, 0}, base}},
		{"retry without the validator's certificate", "00000000000000000000000000000000000000ba", func(a string) {
			f.failed("ut-1", a, host, base)
			f.beatAt("ut-1", a, host, base.Add(6*time.Second), true, true, false, "IDENTITY_FAIL")
		}, want{rateOf{0, 2}, rateOf{0, 1}, base}},
		{"a failed certificate check reached in full", "00000000000000000000000000000000000000bb", func(a string) {
			f.beatAt("ut-1", a, host, base, true, true, false, "IDENTITY_FAIL")
			f.reached("ut-1", a, host, base.Add(6*time.Second))
		}, want{rateOf{2, 2}, rateOf{2, 2}, time.Time{}}},
		{"an older failure no retry reached", "00000000000000000000000000000000000000bc", func(a string) {
			f.failed("ut-1", a, host, base.Add(-10*time.Minute))
			f.failed("ut-1", a, host, base)
			f.reached("ut-1", a, host, base.Add(30*time.Second))
		}, want{rateOf{2, 3}, rateOf{2, 2}, base.Add(-10 * time.Minute)}},
		// From app version 12 a retry answered in plaintext forgives the
		// check in the answered count (rollup.BeatAnswered), and is no help
		// to the certificate's own rate, which it never reached.
		{"retry answered in plaintext", "00000000000000000000000000000000000000bd", func(a string) {
			f.failed("ut-1", a, host, base)
			f.plainAt("ut-1", a, host, base.Add(6*time.Second), true)
		}, want{rateOf{2, 2}, rateOf{0, 0}, time.Time{}}},
		{"retry whose plaintext connection did not answer", "00000000000000000000000000000000000000be", func(a string) {
			f.failed("ut-1", a, host, base)
			f.plainAt("ut-1", a, host, base.Add(6*time.Second), false)
		}, want{rateOf{0, 2}, rateOf{0, 0}, base.Add(6 * time.Second)}},
		{"a check answered in plaintext, retried in full", "00000000000000000000000000000000000000bf", func(a string) {
			f.plainAt("ut-1", a, host, base, true)
			f.reached("ut-1", a, host, base.Add(6*time.Second))
		}, want{rateOf{2, 2}, rateOf{2, 2}, time.Time{}}},
		{"retry answered in plaintext a nanosecond past the minute", "00000000000000000000000000000000000000c0", func(a string) {
			f.failed("ut-1", a, host, base)
			f.plainAt("ut-1", a, host, base.Add(time.Minute+time.Nanosecond), true)
		}, want{rateOf{1, 2}, rateOf{0, 0}, base}},
	}
	for _, c := range cases {
		f.endpoint(c.addr, host)
		c.rows(c.addr)
	}
	check := func(label, addr string, reach, ident rateOf, last *string, w want) {
		t.Helper()
		if reach != w.reach {
			t.Errorf("%s: reachability %+v, want %+v", label, reach, w.reach)
		}
		if ident != w.ident {
			t.Errorf("%s: identity rate %+v, want %+v", label, ident, w.ident)
		}
		switch {
		case w.lastDown.IsZero() && last != nil:
			t.Errorf("%s: last unreachable %s, want none", label, *last)
		case !w.lastDown.IsZero() && (last == nil || *last != store.TS(w.lastDown)):
			t.Errorf("%s: last unreachable %v, want %s", label, last, store.TS(w.lastDown))
		}
	}
	day := beatRows(t, f.st, "24h", time.Time{})
	week := beatRows(t, f.st, "7d", time.Time{})
	ts := f.server()
	for _, c := range cases {
		r := day[c.addr]
		check(c.name+" (24h rows)", c.addr, r.Reachability, r.IdentityValid, r.LastUnreachable, c.want)
		r = week[c.addr]
		check(c.name+" (7d rows)", c.addr, r.Reachability, r.IdentityValid, r.LastUnreachable, c.want)
		var b vantageValidator
		if code := getAny(t, ts, "/v1/validators/"+c.addr+"?window=24h", &b); code != 200 {
			t.Fatalf("%s: validator page %d", c.name, code)
		}
		if b.V.Reachability != c.want.reach {
			t.Errorf("%s: the page's reachability %+v, want %+v", c.name, b.V.Reachability, c.want.reach)
		}
		if (b.V.LastUnreachable == nil) != c.want.lastDown.IsZero() {
			t.Errorf("%s: the page's last unreachable %v", c.name, b.V.LastUnreachable)
		}
	}

	// A window pinned between the check and its retry leaves the retry
	// out, and the check is a failure in it (AsOfNote).
	pin := beatRows(t, f.st, "24h", base.Add(3*time.Second))
	if r := pin[cases[0].addr]; r.Reachability != (rateOf{0, 1}) || r.LastUnreachable == nil || *r.LastUnreachable != store.TS(base) {
		t.Errorf("pinned before the retry: %+v, want 0/1, last unreachable %s", r, store.TS(base))
	}
}

// The network's share counts by the same rule, in the window, with some
// validators excluded, and in the previous window.
func TestTheNetworkCountsARetryWithinAMinuteAsReached(t *testing.T) {
	f := newVantageFixture(t)
	const host = "h:7980"
	in := "00000000000000000000000000000000000000c1"    // forgiven
	late := "00000000000000000000000000000000000000c2"  // reached again 61 s on: a failure
	plain := "00000000000000000000000000000000000000c3" // forgiven by a retry answered in plaintext
	f.endpoint(in, host)
	f.endpoint(late, host)
	f.endpoint(plain, host)
	base := f.now.Add(-2 * time.Hour).Truncate(time.Hour)
	f.failed("ut-1", in, host, base)
	f.reached("ut-1", in, host, base.Add(6*time.Second))
	f.failed("ut-1", late, host, base)
	f.reached("ut-1", late, host, base.Add(61*time.Second))
	f.failed("ut-1", plain, host, base)
	f.plainAt("ut-1", plain, host, base.Add(6*time.Second), true)
	// the day before, in the previous window: one forgiven pair
	prev := f.now.Add(-30 * time.Hour).Truncate(time.Hour)
	f.failed("ut-1", in, host, prev)
	f.reached("ut-1", in, host, prev.Add(20*time.Second))

	var net struct {
		Window rateOf `json:"reachability_window"`
		Prev   *struct {
			Reach rateOf `json:"reachability_window"`
		} `json:"previous"`
	}
	networkOf(t, f.st, "ut-1", "24h", time.Time{}, &net)
	if net.Window != (rateOf{5, 6}) {
		t.Errorf("network: %+v, want 5/6", net.Window)
	}
	if net.Prev == nil || net.Prev.Reach != (rateOf{2, 2}) {
		t.Errorf("previous window: %+v, want 2/2", net.Prev)
	}
	networkOf(t, f.st, "ut-1", "7d", time.Time{}, &net)
	if net.Window != (rateOf{7, 8}) {
		t.Errorf("network over 7d: %+v, want 7/8", net.Window)
	}
	raw, err := api.NetworkExcludingJSON(f.st, "ut-1", "24h", []string{late})
	if err != nil {
		t.Fatal(err)
	}
	var ex struct {
		Window rateOf `json:"reachability_window"`
	}
	if err := json.Unmarshal(raw, &ex); err != nil {
		t.Fatal(err)
	}
	if ex.Window != (rateOf{4, 4}) {
		t.Errorf("network without %s: %+v, want 4/4", late, ex.Window)
	}
}

// A retry after midnight is the next day's row: the failed check at
// 23:59:40 stays a failure, in a day's window and a week's alike, while one
// at 23:58:40 reached at 23:59:10 is forgiven.
func TestARetryAfterMidnightForgivesNothing(t *testing.T) {
	f := newVantageFixture(t)
	const host = "h:7980"
	a := "00000000000000000000000000000000000000d1"
	f.endpoint(a, host)
	mid := f.now.Truncate(24 * time.Hour).Add(-24 * time.Hour) // a UTC midnight over a day ago
	f.failed("ut-1", a, host, mid.Add(-80*time.Second))
	f.reached("ut-1", a, host, mid.Add(-50*time.Second))
	f.failed("ut-1", a, host, mid.Add(-20*time.Second))
	f.reached("ut-1", a, host, mid.Add(10*time.Second))
	for _, w := range []string{"24h", "7d"} {
		r := beatRows(t, f.st, w, mid.Add(time.Hour))[a]
		if r.Reachability != (rateOf{3, 4}) {
			t.Errorf("%s: reachability %+v, want 3/4", w, r.Reachability)
		}
		if r.LastUnreachable == nil || *r.LastUnreachable != store.TS(mid.Add(-20*time.Second)) {
			t.Errorf("%s: last unreachable %v, want %s", w, r.LastUnreachable, store.TS(mid.Add(-20*time.Second)))
		}
	}
}
