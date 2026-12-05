package api

import (
	"strconv"

	"github.com/plsgiveup/fibre/fibre-sentinel/observer/rollup"
)

// The statements the validator list reads its row figures with, one per
// figure, over the rows started in [?1, ?2] (the window's start and end).
// filter is appended to the WHERE clause (a validator, or nothing); its
// argument goes last. They are written here rather than inline in
// validatorRows so that the day partials (dayparts.go) can run the very
// same text over a day's bounds instead of the window's, and the definition
// digest of the kept partials can name it.

// valClassesSQL is the effective-class tally of the assigned in-window rows,
// per validator.
func valClassesSQL(filter string) string {
	cls := rollup.EffectiveClass("")
	return `SELECT validator_address, ` + cls + `, COUNT(*) FROM probe_rows
		WHERE started_at >= ? AND started_at <= ? AND assigned = 1 AND phase = 'in_window'` + filter + `
		GROUP BY validator_address, ` + cls
}

// latencyPopSQL is the population the service-time and transfer-rate
// figures are drawn from: the assigned in-window readings that came back
// HEALTHY (the stored class, not the effective one) with a duration. A
// reading answered in plaintext (plaintext_ok = 1, from app version 12) is
// in it with its whole duration, the TLS connection that failed first
// included: the service time is this observer's wait, kept in the snapshot
// and published by no route. The transfer rate is over the download step
// alone, which on such a row is the plaintext connection's.
const latencyPopSQL = `started_at >= ? AND started_at <= ? AND assigned = 1 AND phase = 'in_window'
			  AND classification = 'HEALTHY' AND total_duration_ms > 0`

// valLatencySQL ranks the population per validator by duration and by
// transfer rate and reads the median and the 95th percentile of the first
// and the median of the second (see validatorRows). Its first three
// arguments are throughputMinBytes; the window's bounds follow.
func valLatencySQL(filter string) string {
	return `SELECT validator_address,
			MAX(CASE WHEN rn = (c + 1) / 2          THEN ms END),
			MAX(CASE WHEN rn = (c * 95 + 99) / 100  THEN ms END),
			MAX(c),
			MAX(CASE WHEN rb = (cb + 1) / 2         THEN bps END),
			MAX(cb)
		FROM (
			SELECT validator_address AS validator_address,
			       total_duration_ms AS ms,
			       CASE WHEN bytes_returned >= ? AND download_ms > 0 THEN bytes_returned * 1000 / download_ms END AS bps,
			       ROW_NUMBER() OVER (PARTITION BY validator_address ORDER BY total_duration_ms) AS rn,
			       COUNT(*)     OVER (PARTITION BY validator_address)                            AS c,
			       ROW_NUMBER() OVER (PARTITION BY validator_address
			                          ORDER BY (bytes_returned IS NULL OR bytes_returned < ? OR download_ms <= 0), bytes_returned * 1000.0 / NULLIF(download_ms, 0)) AS rb,
			       SUM(CASE WHEN bytes_returned >= ? AND download_ms > 0 THEN 1 ELSE 0 END)
			                    OVER (PARTITION BY validator_address)                            AS cb
			FROM probes
			WHERE ` + latencyPopSQL + filter + `
		) GROUP BY validator_address`
}

// valAttestationSQL is the proven, unproven and unknown (validator, blob)
// pairs of the assigned in-window rows, per validator: one per pair, by
// MAX(attested) over its rows in the window.
func valAttestationSQL(filter string) string {
	return `SELECT validator_address,
			COALESCE(SUM(CASE WHEN a = 1 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN a = 0 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN a IS NULL THEN 1 ELSE 0 END), 0)
		FROM (
			SELECT validator_address AS validator_address, MAX(attested) AS a
			FROM probe_rows WHERE started_at >= ? AND started_at <= ? AND assigned = 1 AND phase = 'in_window'` + filter + `
			GROUP BY validator_address, promise_hash
		) GROUP BY validator_address`
}

// valSeenSQL is every reading row per validator, the newest one's start and
// the newest whose effective class is HEALTHY.
func valSeenSQL(filter string) string {
	return `SELECT validator_address, COUNT(*), MAX(started_at),
			MAX(CASE WHEN ` + rollup.EffectiveClass("") + ` = 'HEALTHY' THEN started_at END)
		FROM probe_rows
		WHERE started_at >= ? AND started_at <= ?` + filter + ` GROUP BY validator_address`
}

// valBeatsSQL is this observer's own heartbeats per validator (the third
// argument is its vantage): how many, how many completed TLS, how many of
// those presented an endorsed certificate, the newest that was not reached
// and the newest that was, and how many were answered.
//
// A check is reached when TCP connected and TLS completed or, from app
// version 12, its plaintext connection answered (plaintext_ok, NULL on every
// check that opened none). It is answered, the numerator of
// reachability_window, when TLS completed with a certificate the validator's
// consensus key endorsed or its plaintext connection answered. On a check
// without plaintext_ok the last column is the fourth, and the two dates are
// what they were. The third and fourth stay the certificate's own counts:
// identity_rate_window is read from them alone.
//
// A failed heartbeat that this vantage reached again within a minute, on the
// same day and inside the span, counts as reached: in the second and the
// third when the retry completed TLS with an endorsed certificate
// (rollup.BeatRetried), in the last when it was answered either way
// (rollup.BeatAnswered), and it is no newest unreachable. The newest reached
// needs no such care, as the retry is itself a reached row in the span, and
// later.
//
// The bounds and the vantage are numbered (?1 to ?3) because the retry test
// reads the span's end again; filter keeps its plain ?, which SQLite numbers
// next (?4), so its argument still goes last, and its bare column names the
// outer row.
func valBeatsSQL(filter string) string {
	retried := rollup.BeatRetried("q", "?2")
	answered := rollup.BeatAnswered("q", "?2")
	return `SELECT validator_address, COUNT(*),
			COALESCE(SUM(CASE WHEN q.tcp_ok = 1 AND q.tls_ok = 1 THEN 1 WHEN ` + retried + ` THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN q.tcp_ok = 1 AND q.tls_ok = 1 AND q.identity_ok = 1 THEN 1 WHEN ` + retried + ` THEN 1 ELSE 0 END), 0),
			MAX(CASE WHEN q.tcp_ok = 1 AND (q.tls_ok = 1 OR COALESCE(q.plaintext_ok, 0) = 1) THEN NULL WHEN ` + answered + ` THEN NULL ELSE q.started_at END),
			MAX(CASE WHEN q.tcp_ok = 1 AND (q.tls_ok = 1 OR COALESCE(q.plaintext_ok, 0) = 1) THEN q.started_at END),
			COALESCE(SUM(CASE WHEN ` + beatAnsweredSQL("q") + ` THEN 1 WHEN ` + answered + ` THEN 1 ELSE 0 END), 0)
		FROM reachability q WHERE q.started_at >= ?1 AND q.started_at <= ?2 AND q.outcome <> 'PROBE_ERROR' AND +q.vantage = ?3` + filter + `
		GROUP BY validator_address`
}

// netBeatsSQL is valBeatsSQL's reached share over every validator at once:
// this observer's own heartbeats in [?1, ?2] (?3 is its vantage), and how
// many of them were answered (beatAnsweredSQL: TLS with an endorsed
// certificate or, from app version 12, plaintext) or were answered so again
// within a minute (rollup.BeatAnswered). filter (an exclusion) is appended
// last, with its plain ? arguments after the three.
func netBeatsSQL(filter string) string {
	return `SELECT COUNT(*),
			COALESCE(SUM(CASE WHEN ` + beatAnsweredSQL("q") + ` THEN 1 WHEN ` + rollup.BeatAnswered("q", "?2") + ` THEN 1 ELSE 0 END), 0)
		FROM reachability q WHERE q.started_at >= ?1 AND q.started_at <= ?2 AND q.outcome <> 'PROBE_ERROR' AND +q.vantage = ?3` + filter
}

// beatAnsweredSQL is a heartbeat answered, on the row named alias: TCP
// connected and TLS completed with a certificate the validator's consensus
// key endorsed, or its plaintext connection answered (plaintext_ok, from app
// version 12; NULL on a check that opened none, which then reads as before).
func beatAnsweredSQL(alias string) string {
	p := alias + "."
	return p + `tcp_ok = 1 AND ((` + p + `tls_ok = 1 AND ` + p + `identity_ok = 1) OR COALESCE(` + p + `plaintext_ok, 0) = 1)`
}

// The statements the day partials add beside those: the same populations,
// read as what a merge needs rather than as the figure itself.

// valGapsSQL is the gap rows (NOT_PROBED, PROBE_ERROR) per validator and
// outcome: the network's probe_gaps and probe_gaps_by_outcome, split by
// validator.
func valGapsSQL(filter string) string {
	return `SELECT validator_address, outcome, COUNT(*) FROM probe_rows
		WHERE started_at >= ? AND started_at <= ? AND classification IN ('NOT_PROBED','PROBE_ERROR')` + filter + `
		GROUP BY validator_address, outcome`
}

// valLatencyHistSQL is the service-time population as a histogram per
// validator: how many readings took each whole number of milliseconds.
// The rank the figures read depends only on these counts.
func valLatencyHistSQL(filter string) string {
	return `SELECT validator_address, total_duration_ms, COUNT(*) FROM probes
		WHERE ` + latencyPopSQL + filter + `
		GROUP BY validator_address, total_duration_ms`
}

// valThroughputHistSQL is the transfer-rate population as a histogram per
// validator: how many readings of a large enough shard moved each whole
// number of bytes per second (the figure published), over a shard of at
// least throughputMinBytes.
func valThroughputHistSQL(filter string) string {
	return `SELECT validator_address, bytes_returned * 1000 / download_ms, COUNT(*) FROM probes
		WHERE bytes_returned >= ` + strconv.Itoa(throughputMinBytes) + ` AND download_ms > 0 AND ` + latencyPopSQL + filter + `
		GROUP BY validator_address, bytes_returned * 1000 / download_ms`
}
