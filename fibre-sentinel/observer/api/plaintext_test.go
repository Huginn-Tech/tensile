package api_test

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/plsgiveup/fibre/fibre-sentinel/internal/probe"
	"github.com/plsgiveup/fibre/fibre-sentinel/observer/store"
)

const ptHost = "h:7980"

// ptCheck is one heartbeat of this observer against a validator's host.
type ptCheck struct {
	ago int // minutes before now
	// kind is what the TLS connection showed: good (a certificate the
	// validator's key endorsed), lapsed (the right key, the window over),
	// mismatch (not its key), notls (the handshake failed), tcpfail.
	kind string
	// plain is the plaintext connection: "" when the check opened none,
	// "ok" when the endpoint answered on it, "no" when it did not.
	plain string
	// readiness is the answer the check got, "" when it asked nothing.
	readiness string
}

// ptHeartbeat stores c as the prober records it, through the store's own
// insert, and returns the time it started.
func ptHeartbeat(t *testing.T, st *store.Store, now time.Time, addr string, c ptCheck) string {
	t.Helper()
	at := now.Add(-time.Duration(c.ago) * time.Minute)
	m := probe.Measurement{SchemaVersion: probe.MeasurementSchemaVersion, Vantage: "test", ValidatorAddress: addr, ValidatorHost: ptHost,
		ValidatorSetHeight: 1, ScheduleLabel: "heartbeat", ScheduledAt: at, StartedAt: at, FinishedAt: at,
		Phase: probe.PhasePost, Classification: probe.ClassNotProbed, TotalDurationMS: 40}
	m.DNS = probe.StepResult{Attempted: true, OK: true}
	m.TCP = probe.StepResult{Attempted: true, OK: c.kind != "tcpfail", DurationMS: 12}
	switch c.kind {
	case "good":
		m.TLS = probe.TLSResult{Attempted: true, OK: true, DurationMS: 20, Version: "1.3"}
		m.Identity = probe.IdentityResult{Attempted: true, OK: true}
		m.Outcome = probe.OutcomeReachable
	case "lapsed":
		m.TLS = probe.TLSResult{Attempted: true, OK: true, DurationMS: 20, Version: "1.3"}
		m.Identity = probe.IdentityResult{Attempted: true, Reason: "cert_expired", Stale: true}
		m.Outcome, m.RawError = probe.OutcomeIdentityFail, "certificate expired"
	case "mismatch":
		m.TLS = probe.TLSResult{Attempted: true, OK: true, DurationMS: 20, Version: "1.3"}
		m.Identity = probe.IdentityResult{Attempted: true, Reason: "signature_invalid"}
		m.Outcome, m.RawError = probe.OutcomeIdentityFail, "signature invalid"
	case "notls":
		m.TLS = probe.TLSResult{Attempted: true, DurationMS: 20, Error: "tls: first record does not look like a TLS handshake"}
		m.Outcome, m.RawError = probe.OutcomeTLSFail, m.TLS.Error
	case "tcpfail":
		m.Outcome, m.RawError = probe.OutcomeTCPRefused, "connection refused"
	default:
		t.Fatalf("heartbeat kind %q", c.kind)
	}
	switch c.plain {
	case "":
	case "ok":
		m.Plaintext = &probe.PlaintextResult{Attempted: true, OK: true, DurationMS: 9}
	case "no":
		m.Plaintext = &probe.PlaintextResult{Attempted: true, DurationMS: 5000, Error: "no SETTINGS frame"}
	default:
		t.Fatalf("plaintext %q", c.plain)
	}
	if c.readiness != "" {
		m.Readiness = &probe.ReadinessResult{Status: c.readiness, DurationMS: 3}
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if inserted, err := st.InsertReachability(m, raw); err != nil || !inserted {
		t.Fatalf("heartbeat of %s %d min ago: %v %v", addr, c.ago, inserted, err)
	}
	return store.TS(at)
}

// ptAddr is a validator address of forty hex digits ending in n.
func ptAddr(n int) string { return fmt.Sprintf("%040x", n) }

type ptRate struct{ Num, Den int64 }

// ptRow is what a validator row says of its endpoint, whole (rowsOf).
type ptRow struct {
	Address        string `json:"address"`
	EndpointState  string `json:"endpoint_state"`
	Reachable      *bool  `json:"reachable"`
	IdentityStatus string `json:"identity_status"`
	Plaintext      *bool  `json:"plaintext"`
	Readiness      string `json:"readiness"`
	Reach          ptRate `json:"reachability_window"`
	Identity       ptRate `json:"identity_rate_window"`
}

func ptBool(b *bool) string {
	switch {
	case b == nil:
		return "absent"
	case *b:
		return "true"
	}
	return "false"
}

// From app version 12 a check whose handshake or certificate failed opens
// one plaintext connection, and the endpoint's state, its identity word, its
// readiness and its place in reachability_window follow what that connection
// showed beside what the TLS one did. identity_rate_window stays the
// certificate's own figure.
func TestEndpointStateReadsThePlaintextAnswer(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "observer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Now().UTC().Truncate(time.Second)
	serving := probe.ReadinessServing
	var (
		lapsed   = ptAddr(1) // the right key, the window over, answers in plaintext
		mismatch = ptAddr(2) // not its key, answers in plaintext
		noTLS    = ptAddr(3) // no handshake, answers in plaintext, twice
		once     = ptAddr(4) // no handshake once, after a check that verified
		refused  = ptAddr(5) // not its key, and no answer in plaintext
		down     = ptAddr(6) // no handshake and no answer in plaintext, twice
		flaky    = ptAddr(7) // one failed check after a lapsed one that answered in plaintext
		old      = ptAddr(8) // checks made under the earlier rule: no plaintext connection
	)
	for addr, checks := range map[string][]ptCheck{
		lapsed:   {{10, "lapsed", "ok", serving}, {5, "lapsed", "ok", serving}},
		mismatch: {{10, "mismatch", "ok", serving}, {5, "mismatch", "ok", serving}},
		noTLS:    {{10, "notls", "ok", ""}, {5, "notls", "ok", ""}},
		once:     {{10, "good", "", serving}, {5, "notls", "ok", ""}},
		refused:  {{10, "mismatch", "no", ""}, {5, "mismatch", "no", ""}},
		down:     {{10, "notls", "no", ""}, {5, "notls", "no", ""}},
		flaky:    {{10, "lapsed", "ok", serving}, {5, "tcpfail", "", ""}},
		old:      {{10, "good", "", serving}, {5, "lapsed", "", ""}},
	} {
		for _, c := range checks {
			ptHeartbeat(t, st, now, addr, c)
		}
	}

	type want struct {
		state     string
		up        bool
		identity  string
		plaintext string
		readiness string
		reach     ptRate
		identOK   ptRate
	}
	wants := map[string]want{
		lapsed:   {"reachable", true, "expired", "true", "ready", ptRate{2, 2}, ptRate{0, 2}},
		mismatch: {"reachable", true, "mismatch", "true", "", ptRate{2, 2}, ptRate{0, 2}},
		noTLS:    {"reachable", true, "no_tls", "true", "", ptRate{2, 2}, ptRate{0, 0}},
		// one check without TLS after one with it is not yet "no TLS"
		once:    {"reachable", true, "verified", "true", "unchecked", ptRate{2, 2}, ptRate{1, 1}},
		refused: {"reachable", true, "mismatch", "false", "", ptRate{0, 2}, ptRate{0, 2}},
		down:    {"unreachable", false, "no_tls", "false", "", ptRate{0, 2}, ptRate{0, 0}},
		// the state, the identity and the plaintext answer are the earlier check's
		flaky: {"reachable", true, "expired", "true", "unchecked", ptRate{1, 2}, ptRate{0, 1}},
		old:   {"reachable", true, "expired", "absent", "", ptRate{1, 2}, ptRate{1, 2}},
	}
	var all struct {
		Validators []ptRow `json:"validators"`
	}
	rowsOf(t, st, "test", "all", time.Time{}, &all)
	seen := map[string]bool{}
	for _, v := range all.Validators {
		w, listed := wants[v.Address]
		if !listed {
			continue
		}
		seen[v.Address] = true
		if v.EndpointState != w.state || v.Reachable == nil || *v.Reachable != w.up {
			t.Errorf("%s: state %q reachable %s, want %q %v", v.Address, v.EndpointState, ptBool(v.Reachable), w.state, w.up)
		}
		if v.IdentityStatus != w.identity {
			t.Errorf("%s: identity %q, want %q", v.Address, v.IdentityStatus, w.identity)
		}
		if got := ptBool(v.Plaintext); got != w.plaintext {
			t.Errorf("%s: plaintext %s, want %s", v.Address, got, w.plaintext)
		}
		if v.Readiness != w.readiness {
			t.Errorf("%s: readiness %q, want %q", v.Address, v.Readiness, w.readiness)
		}
		if v.Reach != w.reach {
			t.Errorf("%s: reachability_window %d/%d, want %d/%d", v.Address, v.Reach.Num, v.Reach.Den, w.reach.Num, w.reach.Den)
		}
		if v.Identity != w.identOK {
			t.Errorf("%s: identity_rate_window %d/%d, want %d/%d", v.Address, v.Identity.Num, v.Identity.Den, w.identOK.Num, w.identOK.Den)
		}
	}
	if len(seen) != len(wants) {
		t.Fatalf("%d of %d validators have a row", len(seen), len(wants))
	}

	// the network's figure is the same checks summed
	var net struct {
		Reach ptRate `json:"reachability_window"`
	}
	networkOf(t, st, "test", "all", time.Time{}, &net)
	if net.Reach != (ptRate{10, 16}) {
		t.Errorf("network reachability_window %d/%d, want 10/16", net.Reach.Num, net.Reach.Den)
	}

	// The validator page and the status route publish the row's field, and
	// the newest check its own: a readiness answer is read off a plaintext
	// answer only beside a certificate that has only lapsed.
	ts := httptestServer(t, st)
	for addr, w := range map[string]struct{ plaintext, check, readiness string }{
		lapsed:   {"true", "true", serving},
		mismatch: {"true", "true", ""},
		refused:  {"false", "false", ""},
		flaky:    {"true", "absent", ""},
		old:      {"absent", "absent", ""},
	} {
		var body struct {
			V struct {
				Plaintext *bool `json:"plaintext"`
			} `json:"validator"`
			Check *struct {
				PlaintextOK *bool  `json:"plaintext_ok"`
				Readiness   string `json:"readiness"`
			} `json:"last_endpoint_check"`
		}
		if code := getAny(t, ts, "/v1/validators/"+addr, &body); code != 200 {
			t.Fatalf("%s: %d", addr, code)
		}
		if got := ptBool(body.V.Plaintext); got != w.plaintext {
			t.Errorf("%s: the page's plaintext %s, want %s", addr, got, w.plaintext)
		}
		if body.Check == nil {
			t.Fatalf("%s: no last endpoint check", addr)
		}
		if got := ptBool(body.Check.PlaintextOK); got != w.check || body.Check.Readiness != w.readiness {
			t.Errorf("%s: last check plaintext_ok %s readiness %q, want %s %q", addr, got, body.Check.Readiness, w.check, w.readiness)
		}
		var status struct {
			Plaintext *bool `json:"plaintext"`
			Check     *struct {
				PlaintextOK *bool `json:"plaintext_ok"`
			} `json:"last_endpoint_check"`
		}
		if code := get(t, ts, "/v1/validators/"+addr+"/status?window=all", &status); code != 200 {
			t.Fatalf("%s: status %d", addr, code)
		}
		if got := ptBool(status.Plaintext); got != w.plaintext {
			t.Errorf("%s: the status route's plaintext %s, want %s", addr, got, w.plaintext)
		}
		if status.Check == nil || ptBool(status.Check.PlaintextOK) != w.check {
			t.Errorf("%s: the status route's last check %+v, want plaintext_ok %s", addr, status.Check, w.check)
		}
	}
}

// A reading runs under the rule of its blob's settlement block, so for a
// retention window after the chain reaches app version 12 the readings ask
// in TLS alone while the heartbeat between them asks in plaintext too. When
// such a reading is an endpoint's newest answer and its certificate was
// refused, the plaintext answer of the check before it stands beside the
// reading's certificate, so the endpoint's state does not change with
// whichever row came last. Where the check before opened no plaintext
// connection, which is every check below that version, the state is the
// reading's as it was.
func TestAReadingInTLSAloneKeepsTheChecksPlaintextAnswer(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "observer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Now().UTC().Truncate(time.Second)
	serving := probe.ReadinessServing
	var (
		lapsed   = ptAddr(0x21) // the right key, the window over; the checks were answered in plaintext
		mismatch = ptAddr(0x22) // not its key; the checks were answered in plaintext
		refused  = ptAddr(0x23) // not its key; the checks got no answer in plaintext
		before   = ptAddr(0x24) // checks made under the earlier rule: no plaintext connection
		verified = ptAddr(0x25) // the checks verified the certificate, the reading saw it lapsed
	)
	// two checks each, then a reading that completed TLS and refused the
	// certificate, with no plaintext connection
	for addr, c := range map[string]struct{ kind, plain, readiness, reason string }{
		lapsed:   {"lapsed", "ok", serving, "cert_expired"},
		mismatch: {"mismatch", "ok", serving, "signature_invalid"},
		refused:  {"mismatch", "no", "", "signature_invalid"},
		before:   {"lapsed", "", "", "cert_expired"},
		verified: {"good", "", serving, "cert_expired"},
	} {
		ptHeartbeat(t, st, now, addr, ptCheck{15, c.kind, c.plain, c.readiness})
		ptHeartbeat(t, st, now, addr, ptCheck{10, c.kind, c.plain, c.readiness})
		at := now.Add(-5 * time.Minute)
		m := probe.Measurement{SchemaVersion: probe.AttestationSchemaVersion, Vantage: "test", PromiseHash: "pt" + addr[38:],
			ValidatorAddress: addr, ValidatorHost: ptHost, Assigned: true, Attested: true, ScheduleLabel: "full",
			ScheduledAt: at, StartedAt: at, FinishedAt: at, Phase: probe.PhaseInWindow,
			Outcome: probe.OutcomeIdentityFail, Classification: probe.ClassIdentityMismatch, TotalDurationMS: 40}
		m.DNS = probe.StepResult{Attempted: true, OK: true}
		m.TCP = probe.StepResult{Attempted: true, OK: true, DurationMS: 12}
		m.TLS = probe.TLSResult{Attempted: true, OK: true, DurationMS: 20, Version: "1.3"}
		m.Identity = probe.IdentityResult{Attempted: true, Reason: c.reason, Stale: c.reason == "cert_expired"}
		if m.Identity.Stale {
			m.Classification = probe.ClassIdentityExpired
		}
		insert(t, st, m)
	}

	wants := map[string]struct{ identity, plaintext, readiness string }{
		lapsed:   {"expired", "true", "ready"},
		mismatch: {"mismatch", "true", ""},
		refused:  {"mismatch", "false", ""},
		before:   {"expired", "absent", ""},
		verified: {"expired", "absent", ""},
	}
	var all struct {
		Validators []ptRow `json:"validators"`
	}
	rowsOf(t, st, "test", "all", time.Time{}, &all)
	seen := 0
	for _, v := range all.Validators {
		w, listed := wants[v.Address]
		if !listed {
			continue
		}
		seen++
		if v.EndpointState != "reachable" || v.IdentityStatus != w.identity {
			t.Errorf("%s: state %q identity %q, want reachable %q", v.Address, v.EndpointState, v.IdentityStatus, w.identity)
		}
		if got := ptBool(v.Plaintext); got != w.plaintext {
			t.Errorf("%s: plaintext %s, want %s", v.Address, got, w.plaintext)
		}
		if v.Readiness != w.readiness {
			t.Errorf("%s: readiness %q, want %q", v.Address, v.Readiness, w.readiness)
		}
	}
	if seen != len(wants) {
		t.Fatalf("%d of %d validators have a row", seen, len(wants))
	}
}

type ptAtom struct {
	Entries []struct {
		Title    string `xml:"title"`
		Summary  string `xml:"summary"`
		Category struct {
			Term string `xml:"term,attr"`
		} `xml:"category"`
	} `xml:"entry"`
}

func ptFeed(t *testing.T, ts *httptest.Server, addr string) ptAtom {
	t.Helper()
	resp, err := http.Get(ts.URL + "/v1/validators/" + addr + "/feed.atom")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		t.Fatalf("feed of %s: %d\n%s", addr, resp.StatusCode, body)
	}
	var d ptAtom
	if err := xml.Unmarshal(body, &d); err != nil {
		t.Fatalf("feed of %s: not XML: %v\n%s", addr, err, body)
	}
	return d
}

// summaries are the summaries of the feed's entries of one kind, newest
// first, as the feed lists them.
func (d ptAtom) summaries(kind string) []string {
	var out []string
	for _, e := range d.Entries {
		if e.Category.Term == kind {
			out = append(out, e.Title+" | "+e.Summary)
		}
	}
	return out
}

// A validator's feed counts a heartbeat answered in plaintext as one that
// reached the endpoint: a host that answers in plaintext alone never gets an
// "unreachable" entry, and the entries about a check that answered in
// plaintext say so in their words. No kind is added.
func TestValidatorFeedReadsThePlaintextAnswer(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "observer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Now().UTC().Truncate(time.Second)
	var (
		plainOnly = ptAddr(0x11) // three verified checks, then plaintext alone
		identity  = ptAddr(0x12) // verified, then lapsed with a plaintext answer, then not its key and no answer
		backPlain = ptAddr(0x13) // verified, down, back in plaintext
		backTLS   = ptAddr(0x14) // verified, down, back over TLS
		firstOnly = ptAddr(0x15) // only ever answered in plaintext
	)
	// nine checks five minutes apart, three of each
	run := func(addr string, kinds [3][2]string) {
		for i := 0; i < 9; i++ {
			k := kinds[i/3]
			ptHeartbeat(t, st, now, addr, ptCheck{ago: 45 - 5*i, kind: k[0], plain: k[1]})
		}
	}
	good := [2]string{"good", ""}
	run(plainOnly, [3][2]string{good, {"notls", "ok"}, {"notls", "ok"}})
	run(identity, [3][2]string{good, {"lapsed", "ok"}, {"mismatch", "no"}})
	run(backPlain, [3][2]string{good, {"tcpfail", ""}, {"notls", "ok"}})
	run(backTLS, [3][2]string{good, {"tcpfail", ""}, good})
	for i := 0; i < 3; i++ {
		ptHeartbeat(t, st, now, firstOnly, ptCheck{ago: 15 - 5*i, kind: "notls", plain: "ok"})
	}
	ts := httptestServer(t, st)

	d := ptFeed(t, ts, plainOnly)
	for _, kind := range []string{"unreachable", "recovered", "identity", "identity-restored"} {
		if got := d.summaries(kind); len(got) != 0 {
			t.Errorf("a host answering in plaintext alone has a %q entry: %v", kind, got)
		}
	}
	if got := d.summaries("first-reachable"); len(got) != 1 || !strings.Contains(got[0], "completed a TLS handshake") {
		t.Errorf("first-reachable of a host whose first check completed TLS: %v", got)
	}

	d = ptFeed(t, ts, identity)
	if got := d.summaries("unreachable"); len(got) != 0 {
		t.Errorf("an endpoint that completed TLS throughout has an unreachable entry: %v", got)
	}
	got := d.summaries("identity")
	if len(got) != 2 {
		t.Fatalf("identity entries: %v", got)
	}
	for _, s := range got {
		switch {
		case strings.Contains(s, "endorsement expired"):
			if !strings.HasSuffix(s, "A client that requires TLS will refuse it.") {
				t.Errorf("a lapsed certificate beside a plaintext answer: %s", s)
			}
		case strings.Contains(s, "not endorsed by this validator's key"):
			if !strings.HasSuffix(s, " A client that connects over TLS will refuse it.") || strings.Contains(s, "requires TLS") {
				t.Errorf("a wrong certificate with no plaintext answer: %s", s)
			}
		default:
			t.Errorf("an identity entry of neither kind: %s", s)
		}
	}

	d = ptFeed(t, ts, backPlain)
	if got := d.summaries("unreachable"); len(got) != 1 || !strings.Contains(got[0], "did not complete a TLS handshake on 3 consecutive heartbeats") {
		t.Errorf("unreachable entry: %v", got)
	}
	if got := d.summaries("recovered"); len(got) != 1 || !strings.Contains(got[0], ptHost+" answered again from ") ||
		strings.Contains(got[0], "TLS handshakes") || !strings.HasSuffix(got[0], ", after 15 min unreachable.") {
		t.Errorf("a recovery in plaintext: %v", got)
	}

	d = ptFeed(t, ts, backTLS)
	if got := d.summaries("recovered"); len(got) != 1 || !strings.Contains(got[0], ptHost+" completed TLS handshakes again from ") {
		t.Errorf("a recovery over TLS: %v", got)
	}

	d = ptFeed(t, ts, firstOnly)
	if got := d.summaries("first-reachable"); len(got) != 1 ||
		!strings.HasSuffix(got[0], "The first heartbeat on record that this validator's registered Fibre host answered.") {
		t.Errorf("first-reachable of a host that only ever answered in plaintext: %v", got)
	}
	if len(d.summaries("unreachable"))+len(d.summaries("identity")) != 0 {
		t.Errorf("a host that only ever answered in plaintext has an unreachable or identity entry: %+v", d.Entries)
	}
}
