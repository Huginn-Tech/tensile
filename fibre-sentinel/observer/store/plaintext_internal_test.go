package store

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/plsgiveup/fibre/fibre-sentinel/internal/probe"
	"github.com/plsgiveup/fibre/fibre-sentinel/internal/scan"
)

// ptBeat is the i-th heartbeat of validator v1 whose TLS handshake failed
// with TCP connected, carrying pt as its plaintext connection.
func ptBeat(i int, pt *probe.PlaintextResult) probe.Measurement {
	at := time.Date(2026, 11, 20, 0, 2, 11, 0, time.UTC).Add(time.Duration(i) * 5 * time.Minute)
	m := probe.Measurement{SchemaVersion: 2, Vantage: "v1", ValidatorAddress: "v1", ValidatorHost: "h:7980", ScheduleLabel: "heartbeat",
		ScheduledAt: at, StartedAt: at, Phase: probe.PhasePost, Outcome: probe.OutcomeTLSFail, Classification: probe.ClassNotProbed,
		RawError: "tls: first record does not look like a TLS handshake", TotalDurationMS: 40}
	m.TCP = probe.StepResult{Attempted: true, OK: true, DurationMS: 35}
	m.Plaintext = pt
	return m
}

func ptBeatKey(m probe.Measurement) string {
	return m.Vantage + "|" + m.ValidatorAddress + "|" + m.ScheduledAt.UTC().Format(time.RFC3339Nano)
}

func ptInsertBeat(t *testing.T, st *Store, m probe.Measurement) {
	t.Helper()
	line, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := st.InsertReachability(m, line); err != nil || !ok {
		t.Fatalf("heartbeat %s: %v %v", ptBeatKey(m), ok, err)
	}
}

// ptColumn is plaintext_ok of the one row of table under key.
func ptColumn(t *testing.T, db *sql.DB, table, key string) sql.NullInt64 {
	t.Helper()
	var v sql.NullInt64
	if err := db.QueryRow(`SELECT plaintext_ok FROM `+table+` WHERE dedupe_key = ?`, key).Scan(&v); err != nil {
		t.Fatalf("%s %s: %v", table, key, err)
	}
	return v
}

// ptSet is how many rows of table carry a plaintext_ok.
func ptSet(t *testing.T, db *sql.DB, table string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM ` + table + ` WHERE plaintext_ok IS NOT NULL`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// Migration 32 is the last one, SchemaVersion is its version, and it only
// adds two nullable columns without a default: no statement writes a row,
// and there is no check or backfill, so it never counts as a rewrite.
func TestMigration32IsTheLastAndOnlyAddsColumns(t *testing.T) {
	if SchemaVersion != 32 {
		t.Fatalf("SchemaVersion %d, want 32", SchemaVersion)
	}
	last := migrations[len(migrations)-1]
	if last.version != 32 || last.note != plaintextMigration.note || len(last.stmts) != len(plaintextMigration.stmts) {
		t.Fatalf("the last migration is %d (%s)", last.version, last.note)
	}
	want := []string{
		`ALTER TABLE probes ADD COLUMN plaintext_ok INTEGER`,
		`ALTER TABLE reachability ADD COLUMN plaintext_ok INTEGER`,
	}
	if len(plaintextMigration.stmts) != len(want) {
		t.Fatalf("migration 32 has %d statements, want %d", len(plaintextMigration.stmts), len(want))
	}
	for i, stmt := range plaintextMigration.stmts {
		if stmt != want[i] {
			t.Errorf("migration 32 statement %d:\n%s\nwant\n%s", i, stmt, want[i])
		}
		if !addsColumn(stmt) || reRewrite.MatchString(stmt) {
			t.Errorf("migration 32 has a statement that is not an ADD COLUMN:\n%s", stmt)
		}
	}
	if plaintextMigration.check != nil || plaintextMigration.backfill != nil {
		t.Error("migration 32 has a check or a backfill")
	}
}

// On a store at 31 with rows, migration 32 adds the two columns, moves the
// schema version and nothing else: migration_rewrites and every row are as
// they were, and plaintext_ok is NULL on every reading and every heartbeat
// the store held.
func TestMigration32OnAStoreAt31WithRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "observer.db")
	old := storeWithRowsAt(t, path, 31)
	for i := 0; i < 3; i++ {
		ptInsertBeat(t, old, ptBeat(i, nil))
	}
	for _, table := range []string{"probes", "reachability"} {
		if _, err := old.db.Exec(`SELECT plaintext_ok FROM ` + table + ` LIMIT 1`); err == nil {
			t.Fatalf("%s has plaintext_ok at 31", table)
		}
	}
	before := rowsOf(t, old)
	rewritesBefore, _ := old.Meta(MetaMigrationRewrites)
	old.Close()

	st, err := Open(path)
	if err != nil {
		t.Fatalf("migrating a store at 31: %v", err)
	}
	defer st.Close()
	var version int
	if err := st.db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != SchemaVersion {
		t.Fatalf("schema %d after the migration: %v", version, err)
	}
	if after, _ := st.Meta(MetaMigrationRewrites); after != rewritesBefore || after != "2" {
		t.Errorf("migration_rewrites %q before migration 32, %q after", rewritesBefore, after)
	}
	if after := rowsOf(t, st); after != before {
		t.Errorf("rows %s before migration 32, %s after", before, after)
	}
	if n := tcCount(t, st.db, "reachability"); n != 3 {
		t.Errorf("%d heartbeats after the migration, want 3", n)
	}
	if n := tcCount(t, st.db, "probes"); n != 1 {
		t.Errorf("%d readings after the migration, want 1", n)
	}
	for _, table := range []string{"probes", "reachability"} {
		if n := ptSet(t, st.db, table); n != 0 {
			t.Errorf("%d rows of %s carry plaintext_ok after the migration", n, table)
		}
	}
}

// The column follows the record: NULL when the row opened no plaintext
// connection (no field, or one that was not attempted), 0 when it opened one
// that was not answered, 1 when it was answered. The same for a reading and
// for a heartbeat.
func TestPlaintextColumnFollowsTheRecord(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "observer.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p := ambiguousPublication(0x32, false)
	p.Assignment.Validators = []scan.ValidatorAssignment{{Address: "v1", VotingPower: 7, RowCount: 2, Rows: []int{0, 1}}}
	line, _ := json.Marshal(p)
	if _, err := st.UpsertPublication(p, line); err != nil {
		t.Fatal(err)
	}
	null := sql.NullInt64{}
	cases := []struct {
		name string
		pt   *probe.PlaintextResult
		want sql.NullInt64
	}{
		{"no field", nil, null},
		{"not attempted", &probe.PlaintextResult{}, null},
		{"not answered", &probe.PlaintextResult{Attempted: true, DurationMS: 5000, Error: "no SETTINGS frame"}, sql.NullInt64{Int64: 0, Valid: true}},
		{"answered", &probe.PlaintextResult{Attempted: true, OK: true, DurationMS: 12}, sql.NullInt64{Int64: 1, Valid: true}},
	}
	for i, c := range cases {
		at := p.MustServeUntil.Add(-time.Duration(10+i) * time.Minute)
		m := probe.Measurement{SchemaVersion: 2, Vantage: "v1", PromiseHash: p.PromiseHash, ValidatorAddress: "v1", ScheduleLabel: "full",
			ScheduledAt: at, StartedAt: at, MustServeUntil: p.MustServeUntil, Plaintext: c.pt}
		ml, _ := json.Marshal(m)
		if _, err := st.InsertProbe(m, ml); err != nil {
			t.Fatalf("%s: reading: %v", c.name, err)
		}
		if got := ptColumn(t, st.db, "probes", m.DedupeKey()); got != c.want {
			t.Errorf("%s: probes.plaintext_ok %+v, want %+v", c.name, got, c.want)
		}
		b := ptBeat(i, c.pt)
		ptInsertBeat(t, st, b)
		if got := ptColumn(t, st.db, "reachability", ptBeatKey(b)); got != c.want {
			t.Errorf("%s: reachability.plaintext_ok %+v, want %+v", c.name, got, c.want)
		}
	}
	for _, table := range []string{"probes", "reachability"} {
		if n := ptSet(t, st.db, table); n != 2 {
			t.Errorf("%d rows of %s carry plaintext_ok, want 2", n, table)
		}
	}
}

// The way back is the one-row delete: a store whose version-32 row is
// deleted is at 31 for every opener (the read-only one refuses it), keeps
// the two columns and what they hold, and migration 32 runs again over them
// without error.
func TestMigration32RunsAgainAfterTheOneRowDelete(t *testing.T) {
	path := filepath.Join(t.TempDir(), "observer.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	answered := ptBeat(0, &probe.PlaintextResult{Attempted: true, OK: true, DurationMS: 12})
	ptInsertBeat(t, st, answered)
	ptInsertBeat(t, st, ptBeat(1, nil))
	if _, err := st.db.Exec(`DELETE FROM schema_migrations WHERE version > 31`); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if ro, err := OpenReadOnly(path); err == nil {
		ro.Close()
		t.Fatal("the read-only open accepted a store at 31")
	}

	st, err = Open(path)
	if err != nil {
		t.Fatalf("migration 32 again over its own columns: %v", err)
	}
	defer st.Close()
	var version int
	if err := st.db.QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version != SchemaVersion {
		t.Fatalf("schema %d after the second migration: %v", version, err)
	}
	if got := ptColumn(t, st.db, "reachability", ptBeatKey(answered)); !got.Valid || got.Int64 != 1 {
		t.Errorf("plaintext_ok %+v after the second migration, want 1", got)
	}
	if n := ptSet(t, st.db, "reachability"); n != 1 {
		t.Errorf("%d heartbeats carry plaintext_ok after the second migration, want 1", n)
	}
	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatalf("the read-only open after the second migration: %v", err)
	}
	ro.Close()
}
