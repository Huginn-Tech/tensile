package store

import (
	"github.com/plsgiveup/fibre/fibre-sentinel/internal/probe"
)

// Migration 32 is the plaintext answer of app version 12: from that version
// celestia-app's Fibre client connects in plaintext first and never sees the
// server's certificate, so a request whose TLS handshake or certificate fails
// with TCP connected opens one plaintext connection to the same address
// (probe.PlaintextResult), and plaintext_ok says whether the endpoint
// answered on it. NULL means the request opened none: every row stored
// before the migration, every row of a request made under the earlier rule,
// and every row whose TLS and certificate passed. The figures read the
// column as an added arm, COALESCE(plaintext_ok,0) = 1, so a row without it
// counts exactly as it did.
//
// Two nullable columns and nothing else: no statement writes a row and there
// is no backfill (no record stored before it carries the field), so
// migration_rewrites does not move. The tables' own definitions do move, and
// the API's day partials name them (partsDefinition), so the sealed days are
// derived again once, to the same figures. The schema version moves, which
// keeps every older binary off the store. A store taken back to 31 keeps the
// columns, unread, and the migration runs again over them (applyMigration
// steps over an ADD COLUMN whose column is there).
var plaintextMigration = migration{
	version: 32,
	note:    "plaintext_ok on probes and reachability: whether the one plaintext connection of app version 12 answered; NULL when it was not tried",
	stmts: []string{
		`ALTER TABLE probes ADD COLUMN plaintext_ok INTEGER`,
		`ALTER TABLE reachability ADD COLUMN plaintext_ok INTEGER`,
	},
}

// plaintextOK maps the plaintext connection of a row to a nullable column:
// NULL when it was not tried.
func plaintextOK(m probe.Measurement) any {
	if m.Plaintext == nil || !m.Plaintext.Attempted {
		return nil
	}
	return b2i(m.Plaintext.OK)
}

// plaintextInsert is what an insert of m adds for plaintext_ok: the column,
// its placeholder and its value when the row's plaintext connection was
// tried, and nothing when it was not, so the row is inserted with the
// statement every row was inserted with before the column existed and the
// column is left NULL.
func plaintextInsert(m probe.Measurement) (col, mark string, args []any) {
	v := plaintextOK(m)
	if v == nil {
		return "", "", nil
	}
	return ", plaintext_ok", ", ?", []any{v}
}
