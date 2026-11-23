package api

import (
	"context"
	"database/sql"
	"errors"
)

// endpointCheck is the newest heartbeat against one validator's Fibre host,
// stage by stage, with the error the handshake ended on. It is what an
// operator setting up a server needs to see — DNS, TCP, TLS or the identity
// in the certificate — and the dashboard is the only place outside their own
// machine that can show it.
type endpointCheck struct {
	At             string `json:"at"`
	Host           string `json:"host"`
	Outcome        string `json:"outcome"`
	DNSOK          bool   `json:"dns_ok"`
	TCPOK          bool   `json:"tcp_ok"`
	TCPMS          int64  `json:"tcp_ms"`
	TLSOK          bool   `json:"tls_ok"`
	TLSMS          int64  `json:"tls_ms"`
	IdentityOK     bool   `json:"identity_ok"`
	IdentityReason string `json:"identity_reason,omitempty"`
	// PlaintextOK is whether the endpoint answered on the one plaintext
	// connection this check opened after its TLS handshake or its
	// certificate failed with TCP connected; absent when the check opened
	// none: every check before app version 12, and every one whose TLS and
	// certificate passed.
	PlaintextOK *bool  `json:"plaintext_ok,omitempty"`
	RawError    string `json:"raw_error,omitempty"`
	Vantage     string `json:"vantage"`
	// Readiness is what the endpoint answered when this check asked whether
	// it is ready to take uploads, once the identity was verified, or, from
	// app version 12, once it answered in plaintext with a certificate that
	// has only lapsed: serving, not_serving, not_reported or unmeasured
	// (probe.ReadinessResult). Absent when nothing was asked, and for an
	// endpoint that did not show this validator's key, whose server answers
	// for its own key.
	Readiness string `json:"readiness,omitempty"`
}

// lastEndpointCheck is the newest reachability row for addr up to the
// window's end (so ?as_of= shows the check as it stood then), nil when the
// validator was never checked. It is this observer's own row: when another
// vantage's check confirms the endpoint up (validatorRow.ConfirmedFrom), this
// is still what failed from here.
func (s *Server) lastEndpointCheck(ctx context.Context, addr string, win Window) (*endpointCheck, error) {
	var c endpointCheck
	var dns, tcp, tls, id int
	var raw []byte
	var pt sql.NullInt64
	q := s.q(ctx)
	err := q.QueryRowContext(ctx, `SELECT started_at, validator_host, outcome, dns_ok, tcp_ok, tcp_ms, tls_ok, tls_ms,
			identity_ok, identity_reason, plaintext_ok, raw_error, vantage, raw_json
		FROM reachability WHERE validator_address = ? AND started_at <= ? AND +vantage = ?
		ORDER BY started_at DESC LIMIT 1`, addr, win.endArg(), s.vantage).
		Scan(&c.At, &c.Host, &c.Outcome, &dns, &tcp, &c.TCPMS, &tls, &c.TLSMS, &id, &c.IdentityReason, &pt, &c.RawError, &c.Vantage, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	c.DNSOK, c.TCPOK, c.TLSOK, c.IdentityOK = dns == 1, tcp == 1, tls == 1, id == 1
	if pt.Valid {
		b := pt.Int64 == 1
		c.PlaintextOK = &b
	}
	// The answer is published where it speaks for this validator: the
	// identity verified, or a plaintext answer beside a certificate that has
	// only lapsed (validatorRows reads the validator's readiness by the same
	// rule).
	if (c.TLSOK && c.IdentityOK) || (pt.Valid && pt.Int64 == 1 && lapsedReason(c.IdentityReason)) {
		// a record that cannot be read leaves it out, as if nothing was asked
		if line, err := s.st.ReachRecord(ctx, q, raw); err == nil {
			c.Readiness = readinessStatus(line)
		}
	}
	return &c, nil
}
