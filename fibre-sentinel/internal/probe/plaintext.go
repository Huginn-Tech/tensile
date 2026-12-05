package probe

// The plaintext connection of a request made under the rule of app version
// 12.
//
// From celestia-app v12 a Fibre server takes TLS and plaintext HTTP/2 on its
// one port, and the Fibre client connects in plaintext first: it writes the
// HTTP/2 preface in clear, waits up to 5 s for the server's SETTINGS frame,
// and sends its requests on that connection. It falls back to TLS only for a
// server that does not answer so, and then never sees a certificate it would
// refuse on a server that does (unless the client sets ForceTLS or the server
// force_tls). An endpoint whose handshake or certificate fails is therefore
// no longer one that no client can read from.
//
// That path comes with the v12 Fibre binaries, not with the chain's app
// version: old and new binaries interoperate, and a v12 server whose operator
// upgraded early answers in plaintext before the network activates v12. This
// observer switches at app version 12 all the same, because the app version
// is on chain for every block, so the rule a row was read under never moves
// afterwards; from activation every client and server runs a v12 binary.
//
// This observer still asks over TLS 1.3 first and checks the certificate
// exactly as before, at every app version. Only a request made under the rule
// of PlaintextAppVersion (Input.PlaintextFallback: the blob's settlement
// block, or for an endpoint check the chain, is at or above it), and only
// when that ends in a handshake failure or a certificate failure with TCP
// connected, opens one more connection (plaintextLeg): to the same address,
// after the first is closed, never two open together, so the request holds
// one connection of its server's count at a time and the one slot of
// endpoints.go covers both. It is never opened after a lookup or a connect
// that failed, after this observer's own timeout of the certificate check,
// or after any answer from an established TLS session, and never once the
// request's own time is over. The request's time is not extended for it: the
// wait for the SETTINGS frame is the client's 5 s or what is left of the
// request, whichever is less. To keep that wait whole, a reading's TLS
// handshake under this rule ends 5 s before the request does
// (handshake.tlsDeadline), since a v12 client, which asks in plaintext first,
// never waits on a TLS handshake before it. When the endpoint does not answer in
// plaintext, the row is the TLS connection's, with the attempt beside it
// (Measurement.Plaintext).
//
// probePlaintext, prefixConn and plaintextConn mirror celestia-app
// fibre/internal/grpc/transport.go at v12.0.0-corto (dace3e3; probePlaintext
// and its two connection types), so the question this observer puts to a
// server is the client's own. Not copied: the client's memory of a server that failed
// the probe (transportModes, TLS only for 10 minutes), since every request
// here asks afresh and keeps no state between requests, and stallConn, the
// write deadline of a long-lived connection, since a request's connection
// lives no longer than the request's own time.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"google.golang.org/grpc/credentials"

	"github.com/plsgiveup/fibre/fibre-sentinel/internal/scan"
)

// PlaintextAppVersion is the app version from which a request whose TLS
// handshake or certificate fails is made once more in plaintext
// (scan.PlaintextAppVersion). A constant of the record, like FullReadSince:
// moving it would rewrite how readings already made are judged.
const PlaintextAppVersion = scan.PlaintextAppVersion

// http2Preface is the HTTP/2 client connection preface (RFC 9113 §3.4).
const http2Preface = "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n"

// plaintextProbeTimeout bounds the wait for a server's SETTINGS frame on a
// plaintext connection, as the client's probeTimeout does.
const plaintextProbeTimeout = 5 * time.Second

// ctxEnded reports ctx's cancellation error, treating an elapsed deadline as
// DeadlineExceeded even when the context's own timer has not fired yet.
func ctxEnded(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d, ok := ctx.Deadline(); ok && !time.Now().Before(d) {
		return context.DeadlineExceeded
	}
	return nil
}

// probePlaintext sends the HTTP/2 preface and expects a SETTINGS frame back,
// within plaintextProbeTimeout or what is left of ctx, whichever is less.
// The returned connection replays the frame header and drops gRPC's own
// preface write, so gRPC sees an ordinary new connection.
func probePlaintext(ctx context.Context, raw net.Conn) (*plaintextConn, error) {
	deadline := time.Now().Add(plaintextProbeTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	if err := raw.SetDeadline(deadline); err != nil {
		return nil, err
	}
	// Unblock the probe's read and write if ctx is cancelled before its
	// deadline.
	stop := context.AfterFunc(ctx, func() { _ = raw.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	if _, err := raw.Write([]byte(http2Preface)); err != nil {
		return nil, err
	}
	var hdr [9]byte
	if _, err := io.ReadFull(raw, hdr[:]); err != nil {
		return nil, err
	}
	// Frame header: 24-bit length, type, flags, stream ID. The server's first
	// frame must be a non-ACK SETTINGS frame on stream 0.
	const frameSettings, flagAck = 0x4, 0x1
	if hdr[3] != frameSettings || hdr[4]&flagAck != 0 || !bytes.Equal(hdr[5:9], []byte{0, 0, 0, 0}) {
		return nil, fmt.Errorf("unexpected first frame %x", hdr)
	}
	if err := raw.SetDeadline(time.Time{}); err != nil {
		return nil, err
	}
	return &plaintextConn{prefixConn: prefixConn{Conn: raw, prefix: hdr[:]}, skip: len(http2Preface)}, nil
}

// prefixConn replays already-read bytes before reading from the connection.
type prefixConn struct {
	net.Conn
	prefix []byte
}

func (c *prefixConn) Read(p []byte) (int, error) {
	if len(c.prefix) > 0 {
		n := copy(p, c.prefix)
		c.prefix = c.prefix[n:]
		return n, nil
	}
	return c.Conn.Read(p)
}

// plaintextConn is a connection whose server answered the plaintext probe. It
// replays the server's first frame header and drops the preface gRPC writes,
// since the probe already sent it.
type plaintextConn struct {
	prefixConn
	skip int
}

func (c *plaintextConn) Write(p []byte) (int, error) {
	if c.skip == 0 {
		return c.Conn.Write(p)
	}
	n := min(c.skip, len(p))
	sent := len(http2Preface) - c.skip
	if string(p[:n]) != http2Preface[sent:sent+n] {
		return 0, errors.New("unexpected write before HTTP/2 preface")
	}
	c.skip -= n
	if n == len(p) {
		return n, nil
	}
	m, err := c.Conn.Write(p[n:])
	return n + m, err
}

// plainCreds hands grpc-go a plaintext connection whose server already
// answered the probe (plaintextConn): the connection is the one handOff
// yields, used as it is, with no handshake.
type plainCreds struct{}

func (plainCreds) ClientHandshake(_ context.Context, _ string, raw net.Conn) (net.Conn, credentials.AuthInfo, error) {
	return raw, plainAuth, nil
}

func (plainCreds) ServerHandshake(net.Conn) (net.Conn, credentials.AuthInfo, error) {
	return nil, nil, errors.New("plainCreds: client side only")
}

func (plainCreds) Info() credentials.ProtocolInfo {
	return credentials.ProtocolInfo{SecurityProtocol: "insecure"}
}

func (c plainCreds) Clone() credentials.TransportCredentials { return c }

func (plainCreds) OverrideServerName(string) error { return nil }

// plainInfo is the credentials.AuthInfo of a plaintext connection.
type plainInfo struct{ credentials.CommonAuthInfo }

func (plainInfo) AuthType() string { return "insecure" }

var plainAuth = plainInfo{credentials.CommonAuthInfo{SecurityLevel: credentials.NoSecurity}}

// plaintextLeg opens the one plaintext connection of a request and records
// it on m. failed is the outcome of the request's TLS connection, which the
// caller has closed, and addr the address that connection reached. It
// returns the connection when the endpoint answered, for the caller to ask
// on and close, and nil when it did not or was not asked.
//
// It is asked only under the rule of PlaintextAppVersion and only after a
// handshake or a certificate that failed: this observer's own timeout of the
// certificate check (PROBE_ERROR) says nothing of the endpoint and opens
// nothing. Once the request's time is over nothing is opened either and the
// row carries no attempt. The connect goes through the request's own dialer
// (Input.dialTCP) under the request's context, so it is bounded as the first
// connect was and ends with the request.
func plaintextLeg(ctx context.Context, in Input, to StepTimeouts, m *Measurement, failed Outcome, addr string) net.Conn {
	if !in.PlaintextFallback || (failed != OutcomeTLSFail && failed != OutcomeIdentityFail) {
		return nil
	}
	if ctxEnded(ctx) != nil {
		return nil
	}
	t0 := time.Now()
	dctx, cancel := context.WithTimeout(ctx, to.TCP)
	conn, err := in.dialTCP(dctx, addr)
	cancel()
	if err != nil {
		m.Plaintext = &PlaintextResult{Attempted: true, DurationMS: sinceMS(t0), Error: clip("connect: " + err.Error())}
		return nil
	}
	pc, err := probePlaintext(ctx, conn)
	if err != nil {
		_ = conn.Close()
		m.Plaintext = &PlaintextResult{Attempted: true, DurationMS: sinceMS(t0), Error: clip(err.Error())}
		return nil
	}
	m.Plaintext = &PlaintextResult{Attempted: true, OK: true, DurationMS: sinceMS(t0)}
	return pc
}
