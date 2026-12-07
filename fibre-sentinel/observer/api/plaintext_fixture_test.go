package api_test

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/plsgiveup/fibre/fibre-sentinel/internal/probe"
	"github.com/plsgiveup/fibre/fibre-sentinel/observer/api"
	"github.com/plsgiveup/fibre/fibre-sentinel/observer/ingest"
	"github.com/plsgiveup/fibre/fibre-sentinel/observer/rollup"
	"github.com/plsgiveup/fibre/fibre-sentinel/observer/store"
)

// valBeatsBefore is valBeatsSQL as it was before plaintext_ok existed, with
// the retry rule it already had (rollup.BeatRetried): six columns, a check
// reached on TCP and TLS alone.
var valBeatsBefore = `SELECT validator_address, COUNT(*),
		COALESCE(SUM(CASE WHEN q.tcp_ok = 1 AND q.tls_ok = 1 THEN 1 WHEN ` + rollup.BeatRetried("q", "?2") + ` THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN q.tcp_ok = 1 AND q.tls_ok = 1 AND q.identity_ok = 1 THEN 1 WHEN ` + rollup.BeatRetried("q", "?2") + ` THEN 1 ELSE 0 END), 0),
		MAX(CASE WHEN q.tcp_ok = 1 AND q.tls_ok = 1 THEN NULL WHEN ` + rollup.BeatRetried("q", "?2") + ` THEN NULL ELSE q.started_at END),
		MAX(CASE WHEN q.tcp_ok = 1 AND q.tls_ok = 1 THEN q.started_at END)
	FROM reachability q WHERE q.started_at >= ?1 AND q.started_at <= ?2 AND q.outcome <> 'PROBE_ERROR' AND +q.vantage = ?3
	GROUP BY validator_address`

// obligationBucketsBefore is rollup.ObligationBuckets as it was before
// plaintext_ok existed: the statement of today with the four places that
// name the column put back as they stood (reached on tls_ok alone, the
// column out of both arms of store.ObligationRowsVerified and out of the
// inner select). It fails when the statement names the column anywhere else.
func obligationBucketsBefore(t *testing.T) string {
	t.Helper()
	q := rollup.ObligationBuckets
	for _, r := range [][2]string{
		{"(tls_ok = 1 OR COALESCE(plaintext_ok,0) = 1)) AS reached", "tls_ok = 1) AS reached"},
		{"pr.tls_ok, pr.plaintext_ok, pr.must_serve_until", "pr.tls_ok, pr.must_serve_until"},
		{"next_attempt_due, plaintext_ok FROM probes", "next_attempt_due FROM probes"},
		{"0, 0, NULL, NULL FROM sampled_out_rows", "0, 0, NULL FROM sampled_out_rows"},
	} {
		if !strings.Contains(q, r[0]) {
			t.Fatalf("the obligation buckets no longer hold %q", r[0])
		}
		q = strings.ReplaceAll(q, r[0], r[1])
	}
	if strings.Contains(q, "plaintext") || q == rollup.ObligationBuckets {
		t.Fatalf("the statement before the column still names it, or is today's:\n%s", q)
	}
	return q
}

// queryRows is every row q reads, each value printed.
func queryRows(t *testing.T, st *store.Store, q string, args ...any) [][]string {
	t.Helper()
	rows, err := st.DB().Query(q, args...)
	if err != nil {
		t.Fatalf("%v\n%s", err, q)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var out [][]string
	for rows.Next() {
		v := make([]any, len(cols))
		p := make([]any, len(cols))
		for i := range v {
			p[i] = &v[i]
		}
		if err := rows.Scan(p...); err != nil {
			t.Fatal(err)
		}
		line := make([]string, len(cols))
		for i, x := range v {
			if b, isBytes := x.([]byte); isBytes {
				x = string(b)
			}
			line[i] = fmt.Sprint(x)
		}
		out = append(out, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// bodyOf is the body of a route that answers 200.
func bodyOf(t *testing.T, ts *httptest.Server, path string) string {
	t.Helper()
	resp, err := http.Get(ts.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != 200 || len(b) == 0 {
		t.Fatalf("%s: %d, %d bytes, %v", path, resp.StatusCode, len(b), err)
	}
	return string(b)
}

// A store whose records carry no plaintext field, which is every store below
// app version 12, gives the figures it gave: no row has plaintext_ok, the
// statements that now read the column return over it what the statements
// before the column returned, and no route publishes the new fields.
func TestRowsWithoutThePlaintextFieldGiveTheSameFigures(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "observer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Now().UTC().Truncate(time.Second)
	// the sample record, as serverAndStore reads it
	if _, err := ingest.Publications(st, filepath.Join(sampleDir, "publications.jsonl"), now); err != nil {
		t.Fatal(err)
	}
	if _, err := ingest.Measurements(st, filepath.Join(sampleDir, "measurements.jsonl"), now); err != nil {
		t.Fatal(err)
	}
	if err := ingest.State(st, filepath.Join(sampleDir, "state.json"), now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.StartRun("collector", "test", "t", now); err != nil {
		t.Fatal(err)
	}
	// two blobs read in full, so the buckets hold obligations of every kind:
	// served, not served, and counted neither way with TLS up and without
	created, msu := now.Add(-2*time.Hour), now.Add(-30*time.Minute)
	at := msu.Add(-10 * time.Minute)
	insertReading(t, st, "pf1", created, msu, 4, probe.EndReadLabel, at, []endVal{
		{addr: selfAddrs["kept"], rows: 4, w: ok},
		{addr: selfAddrs["earlyonly"], rows: 2, w: local},
		{addr: selfAddrs["silent"], rows: 2, w: skipped},
	})
	insertReading(t, st, "pf2", created, msu, 2, probe.EndReadLabel, at, []endVal{
		{addr: selfAddrs["broke"], rows: 2, w: gone},
		{addr: selfAddrs["silent"], rows: 2, w: refused},
	})
	// heartbeats of every kind, none with the field: a good certificate, a
	// wrong one, a lapsed one, no TLS, no TCP
	beats := map[string][]ptCheck{
		selfAddrs["kept"]:      {{ago: 25, kind: "good"}, {ago: 20, kind: "good"}, {ago: 15, kind: "lapsed"}, {ago: 10, kind: "good"}},
		selfAddrs["broke"]:     {{ago: 25, kind: "good"}, {ago: 20, kind: "mismatch"}, {ago: 15, kind: "notls"}, {ago: 10, kind: "tcpfail"}},
		selfAddrs["earlyonly"]: {{ago: 25, kind: "notls"}, {ago: 20, kind: "notls"}},
		selfAddrs["silent"]:    {{ago: 25, kind: "tcpfail"}, {ago: 20, kind: "lapsed"}, {ago: 15, kind: "mismatch"}},
	}
	for addr, checks := range beats {
		for _, c := range checks {
			ptHeartbeat(t, st, now, addr, c)
		}
	}

	for _, table := range []string{"probes", "reachability"} {
		n := queryRows(t, st, `SELECT COUNT(*), COALESCE(SUM(plaintext_ok IS NOT NULL), 0) FROM `+table)
		if n[0][0] == "0" || n[0][1] != "0" {
			t.Fatalf("%s: %s rows, %s with plaintext_ok", table, n[0][0], n[0][1])
		}
	}

	// The heartbeats per validator: the six columns as they were, and the
	// new seventh the fourth (reached with an endorsed certificate).
	const lo, hi = "0000", "9999"
	before := queryRows(t, st, valBeatsBefore+" ORDER BY validator_address", lo, hi, "test")
	after := queryRows(t, st, api.ValBeatsSQL()+" ORDER BY validator_address", lo, hi, "test")
	if len(before) != len(beats) || len(after) != len(before) {
		t.Fatalf("%d validators before, %d after, want %d", len(before), len(after), len(beats))
	}
	for i := range before {
		if len(after[i]) != 7 || !reflect.DeepEqual(after[i][:6], before[i]) {
			t.Errorf("heartbeats of %s: %v, before the column %v", before[i][0], after[i], before[i])
			continue
		}
		if after[i][6] != before[i][3] {
			t.Errorf("heartbeats of %s: answered %s, endorsed %s", before[i][0], after[i][6], before[i][3])
		}
	}

	// The obligation buckets, a row per validator and blob.
	const tail = `) GROUP BY validator_address, promise_hash ORDER BY validator_address, promise_hash`
	args := []any{store.TS(now), lo, hi, hi, lo}
	bBefore := queryRows(t, st, obligationBucketsBefore(t)+tail, args...)
	bAfter := queryRows(t, st, rollup.ObligationBuckets+tail, args...)
	if len(bBefore) < 5 {
		t.Fatalf("%d obligation buckets, want the five the two readings give at least", len(bBefore))
	}
	if !reflect.DeepEqual(bAfter, bBefore) {
		t.Errorf("obligation buckets moved:\n%v\nbefore the column\n%v", bAfter, bBefore)
	}

	// No route publishes plaintext or plaintext_ok.
	ts := httptestServer(t, st)
	for _, path := range []string{
		"/v1/validators?window=all", "/v1/network?window=all",
		"/v1/validators/" + selfAddrs["broke"], "/v1/validators/" + selfAddrs["broke"] + "/status?window=all",
		"/v1/validators/" + selfAddrs["earlyonly"], "/v1/probes?blob=pf2&limit=1000",
	} {
		if body := bodyOf(t, ts, path); strings.Contains(body, `"plaintext`) {
			t.Errorf("%s publishes a plaintext field over rows that carry none:\n%s", path, body)
		}
	}
}
