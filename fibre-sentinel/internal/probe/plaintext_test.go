package probe

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/celestiaorg/celestia-app/v12/pkg/rsema1d/rlc"
	fibretypes "github.com/celestiaorg/celestia-app/v12/x/fibre/types"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	tlsverify "github.com/plsgiveup/fibre/fibre-tlsverify"
)

// chanListener is a listener a test feeds connections by hand: each of the
// two servers behind one port (startDualFibre) accepts from one.
type chanListener struct {
	c    chan net.Conn
	addr net.Addr
	done chan struct{}
	once sync.Once
}

func newChanListener(addr net.Addr) *chanListener {
	return &chanListener{c: make(chan net.Conn), addr: addr, done: make(chan struct{})}
}

func (l *chanListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.c:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *chanListener) Close() error {
	l.once.Do(func() { close(l.done) })
	return nil
}

func (l *chanListener) Addr() net.Addr { return l.addr }

// startPlainFibre serves a Fibre gRPC endpoint in plaintext only, with no
// TLS on its port, and returns its host:port and the listener's connection
// counter. h, when set, answers the health service.
func startPlainFibre(t *testing.T, srv fibretypes.FibreServer, h healthpb.HealthServer) (string, *countingListener) {
	t.Helper()
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln := &countingListener{Listener: raw}
	gs := grpc.NewServer()
	fibretypes.RegisterFibreServer(gs, srv)
	if h != nil {
		healthpb.RegisterHealthServer(gs, h)
	}
	go func() { _ = gs.Serve(ln) }()
	t.Cleanup(gs.Stop)
	return ln.Addr().String(), ln
}

// startDualFibre serves a Fibre gRPC endpoint that takes TLS (with cert) and
// plaintext HTTP/2 on one port, chosen by the first byte of the connection,
// as a celestia-app v12 server does. It returns its host:port and the
// counter of the TCP connections the port accepted, whichever way each went.
func startDualFibre(t *testing.T, cert tls.Certificate, srv fibretypes.FibreServer, h healthpb.HealthServer) (string, *countingListener) {
	t.Helper()
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln := &countingListener{Listener: raw}
	overTLS, inClear := newChanListener(raw.Addr()), newChanListener(raw.Addr())
	tlsSrv := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS13,
	})))
	plainSrv := grpc.NewServer()
	for _, gs := range []*grpc.Server{tlsSrv, plainSrv} {
		fibretypes.RegisterFibreServer(gs, srv)
		if h != nil {
			healthpb.RegisterHealthServer(gs, h)
		}
	}
	go func() { _ = tlsSrv.Serve(overTLS) }()
	go func() { _ = plainSrv.Serve(inClear) }()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				first := make([]byte, 1)
				_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
				if _, err := io.ReadFull(c, first); err != nil {
					_ = c.Close()
					return
				}
				_ = c.SetReadDeadline(time.Time{})
				to := inClear
				if first[0] == 0x16 { // a TLS handshake record: the ClientHello
					to = overTLS
				}
				select {
				case to.c <- &prefixConn{Conn: c, prefix: first}:
				case <-to.done:
					_ = c.Close()
				}
			}()
		}
	}()
	t.Cleanup(func() {
		tlsSrv.Stop()
		plainSrv.Stop()
		_ = raw.Close()
	})
	return ln.Addr().String(), ln
}

// notFoundFibre answers every DownloadShard with NOT_FOUND and counts them
// in calls, when set.
func notFoundFibre(calls *atomic.Int32) *fakeFibre {
	return &fakeFibre{download: func(context.Context, *fibretypes.DownloadShardRequest) (*fibretypes.DownloadShardResponse, error) {
		if calls != nil {
			calls.Add(1)
		}
		return nil, status.Error(codes.NotFound, "shard not found")
	}}
}

// impostor is a certificate that is valid and endorsed by one consensus key,
// and another validator's key, the one a request expects: the handshake
// completes and the certificate is refused.
func impostor(t *testing.T) (tls.Certificate, ed25519.PublicKey) {
	t.Helper()
	_, consPriv, _ := ed25519.GenerateKey(rand.Reader)
	otherPub, _, _ := ed25519.GenerateKey(rand.Reader)
	now := time.Now()
	return fibreCert(t, consPriv, "test-chain", now.Add(-time.Hour), now.Add(24*time.Hour)), otherPub
}

// carriesPlaintext reports whether a row's JSON has the plaintext field.
func carriesPlaintext(t *testing.T, m Measurement) bool {
	t.Helper()
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Contains(string(raw), `"plaintext":`)
}

// A request whose TLS handshake and certificate pass is one connection under
// the rule of app version 12 too, on a server that takes TLS only and on one
// that would also answer in plaintext: nothing more is opened and the row
// has no plaintext field.
func TestPlaintext_GoodTLSOpensNoSecondConnection(t *testing.T) {
	consPub, consPriv, _ := ed25519.GenerateKey(rand.Reader)
	now := time.Now()
	cert := fibreCert(t, consPriv, "test-chain", now.Add(-time.Hour), now.Add(24*time.Hour))
	for _, tc := range []struct {
		name  string
		start func(t *testing.T) (string, *countingListener)
	}{
		{"a server that takes TLS only", func(t *testing.T) (string, *countingListener) {
			return startFibre(t, cert, notFoundFibre(nil))
		}},
		{"a server that takes both", func(t *testing.T) (string, *countingListener) {
			return startDualFibre(t, cert, notFoundFibre(nil), nil)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host, ln := tc.start(t)
			in := probeInput(host, consPub)
			in.PlaintextFallback = true
			m := Run(context.Background(), in, mustCoder(t), StepTimeouts{})
			if m.Outcome != OutcomeNotFound {
				t.Fatalf("outcome = %s (%s), want %s", m.Outcome, m.RawError, OutcomeNotFound)
			}
			if !m.TLS.OK || !m.Identity.OK || !m.TLS.SharedWithDownload {
				t.Errorf("tls=%+v identity=%+v", m.TLS, m.Identity)
			}
			if m.Plaintext != nil || carriesPlaintext(t, m) {
				t.Errorf("a plaintext connection is on the row of a request whose TLS passed: %+v", m.Plaintext)
			}
			if n := ln.accepted.Load(); n != 1 {
				t.Errorf("server accepted %d connections for one request, want 1", n)
			}

			in.SkipDownload = true
			m = Run(context.Background(), in, nil, StepTimeouts{})
			if m.Outcome != OutcomeReachable || m.Plaintext != nil {
				t.Fatalf("endpoint check: outcome=%s plaintext=%+v", m.Outcome, m.Plaintext)
			}
			if n := ln.accepted.Load(); n != 2 {
				t.Errorf("server accepted %d connections for two requests, want 2", n)
			}
		})
	}
}

// A server that shows another key's certificate and answers in plaintext,
// read under the rule of app version 12: the request is made once more on a
// second connection, the row's download and outcome are that connection's
// (here NOT_FOUND, with the class that answer has always had), and the TLS
// and identity results stay on the row beside the plaintext fact. The
// endpoint check keeps the certificate's outcome, records the plaintext
// answer beside it, and asks readiness on the connection that answered.
func TestPlaintext_BadCertificateThenPlaintextAnswers(t *testing.T) {
	cert, otherPub := impostor(t)
	var calls atomic.Int32
	health := &fixedHealth{st: healthpb.HealthCheckResponse_SERVING}
	host, ln := startDualFibre(t, cert, notFoundFibre(&calls), health)

	in := probeInput(host, otherPub)
	in.PlaintextFallback = true
	m := Run(context.Background(), in, mustCoder(t), StepTimeouts{})
	if m.Outcome != OutcomeNotFound {
		t.Fatalf("outcome = %s (%s), want the plaintext connection's %s", m.Outcome, m.RawError, OutcomeNotFound)
	}
	if !m.TLS.OK || m.Identity.OK || m.Identity.Reason != string(tlsverify.ReasonSignatureInvalid) {
		t.Errorf("the TLS connection's results did not stay on the row: tls=%+v identity=%+v", m.TLS, m.Identity)
	}
	if m.Plaintext == nil || !m.Plaintext.Attempted || !m.Plaintext.OK || m.Plaintext.Error != "" {
		t.Fatalf("plaintext = %+v, want attempted and answered", m.Plaintext)
	}
	if m.TLS.SharedWithDownload {
		t.Error("the download is recorded as riding the TLS session; it rode the plaintext connection")
	}
	if !m.Download.Attempted || m.Download.RPCCode != "NotFound" || m.Download.RPC != downloadRPCUnary {
		t.Errorf("download = %+v", m.Download)
	}
	if m.Classification != ClassFault || m.ClassificationReason != "assigned shard not found while under retention obligation" {
		t.Errorf("class = %s (%q), want the class NOT_FOUND has in the window", m.Classification, m.ClassificationReason)
	}
	if strings.Contains(m.RawError, "fibre tls identity") {
		t.Errorf("raw error %q is the certificate's, not the answer's", m.RawError)
	}
	if shareable(m) {
		t.Error("an answer about a blob, given in plaintext, is shareable between attempts")
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("DownloadShard reached the server %d times, want 1", n)
	}
	if n := ln.accepted.Load(); n != 2 {
		t.Errorf("server accepted %d connections, want 2 (TLS, then plaintext)", n)
	}

	// the endpoint check
	hb := probeInput(host, otherPub)
	hb.PlaintextFallback, hb.SkipDownload, hb.AskReadiness = true, true, true
	m = Run(context.Background(), hb, nil, StepTimeouts{})
	if m.Outcome != OutcomeIdentityFail || m.Classification != ClassIdentityMismatch {
		t.Fatalf("endpoint check: outcome=%s class=%s (%s), want the certificate's", m.Outcome, m.Classification, m.RawError)
	}
	if m.Plaintext == nil || !m.Plaintext.OK {
		t.Fatalf("endpoint check: plaintext = %+v, want answered", m.Plaintext)
	}
	if m.ClassificationReason != "TLS certificate is not endorsed by this validator's consensus key; the endpoint answered in plaintext" {
		t.Errorf("endpoint check: reason %q", m.ClassificationReason)
	}
	if m.Readiness == nil || m.Readiness.Status != ReadinessServing {
		t.Fatalf("endpoint check: readiness %+v, want %s asked on the plaintext connection", m.Readiness, ReadinessServing)
	}
	if n := health.asked.Load(); n != 1 {
		t.Errorf("readiness asked %d times, want 1", n)
	}
	if m.Download.Attempted || calls.Load() != 1 {
		t.Errorf("an endpoint check asked for a blob: %+v", m.Download)
	}
	if n := ln.accepted.Load(); n != 4 {
		t.Errorf("server accepted %d connections after the endpoint check, want 4", n)
	}

	// without the readiness question the plaintext connection is closed
	hb.AskReadiness = false
	m = Run(context.Background(), hb, nil, StepTimeouts{})
	if m.Outcome != OutcomeIdentityFail || m.Plaintext == nil || !m.Plaintext.OK || m.Readiness != nil {
		t.Fatalf("not asked: outcome=%s plaintext=%+v readiness=%+v", m.Outcome, m.Plaintext, m.Readiness)
	}
	if n := health.asked.Load(); n != 1 {
		t.Errorf("readiness asked %d times, want still 1", n)
	}
}

// The validator's own rows, verified against the commitment, handed over in
// plaintext by a server whose certificate is another key's: served, as a
// client that connects in plaintext reads it. Read under the earlier rule,
// the same server is not asked for the blob at all.
func TestPlaintext_OwnRowsOverPlaintextAreServed(t *testing.T) {
	const k, total = 4, 16
	coder, err := NewCoder(k, total)
	if err != nil {
		t.Fatal(err)
	}
	rows := make([][]byte, total)
	for i := range rows {
		rows[i] = make([]byte, 64)
		if i < k {
			if _, err := rand.Read(rows[i]); err != nil {
				t.Fatal(err)
			}
		}
	}
	ed, err := coder.c.Encode(rows)
	if err != nil {
		t.Fatal(err)
	}
	commit := ed.Commitment()
	shard := &fibretypes.BlobShard{Rlcs: rlc.Marshal(ed.RLC())}
	for r := 0; r < 4; r++ {
		pr, err := ed.GenerateRowProof(r)
		if err != nil {
			t.Fatal(err)
		}
		shard.Rows = append(shard.Rows, &fibretypes.BlobRow{Index: uint32(r), Data: append([]byte(nil), pr.Row...), Proof: pr.RowProof})
	}
	cert, otherPub := impostor(t)
	var calls atomic.Int32
	host, ln := startDualFibre(t, cert, &fakeFibre{download: func(context.Context, *fibretypes.DownloadShardRequest) (*fibretypes.DownloadShardResponse, error) {
		calls.Add(1)
		return &fibretypes.DownloadShardResponse{Shard: shard}, nil
	}}, nil)

	in := probeInput(host, otherPub) // rows 0..3, the ones the server holds
	copy(in.Commitment[:], commit[:])
	in.CommitmentHex = hex.EncodeToString(commit[:])

	// under the earlier rule: the certificate's answer, and no blob asked for
	m := Run(context.Background(), in, coder, StepTimeouts{})
	if m.Outcome != OutcomeIdentityFail || m.Plaintext != nil || m.Download.Attempted || calls.Load() != 0 {
		t.Fatalf("below the version: outcome=%s plaintext=%+v download=%+v calls=%d", m.Outcome, m.Plaintext, m.Download, calls.Load())
	}
	if n := ln.accepted.Load(); n != 1 {
		t.Fatalf("below the version: server accepted %d connections, want 1", n)
	}

	in.PlaintextFallback = true
	m = Run(context.Background(), in, coder, StepTimeouts{})
	if m.Outcome != OutcomeServedOK || m.Classification != ClassHealthy {
		t.Fatalf("outcome=%s class=%s (%s), want %s", m.Outcome, m.Classification, m.RawError, OutcomeServedOK)
	}
	if m.ClassificationReason != "served assigned rows, verified against commitment and assignment" {
		t.Errorf("reason %q", m.ClassificationReason)
	}
	if !m.Download.OK || !m.Download.CommitmentVerified || !m.Download.AssignmentVerified || m.Download.RowsReturned != 4 {
		t.Errorf("download = %+v", m.Download)
	}
	if m.RawError != "" {
		t.Errorf("a served row carries the certificate's error: %q", m.RawError)
	}
	if !m.TLS.OK || m.Identity.OK || m.Identity.Error == "" || m.TLS.SharedWithDownload {
		t.Errorf("the TLS connection's results did not stay on the row: tls=%+v identity=%+v", m.TLS, m.Identity)
	}
	if m.Plaintext == nil || !m.Plaintext.OK {
		t.Errorf("plaintext = %+v, want answered", m.Plaintext)
	}
	if !m.fullServed() || shareable(m) {
		t.Errorf("served=%v shareable=%v, want served and not shareable", m.fullServed(), shareable(m))
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("DownloadShard reached the server %d times, want 1", n)
	}
}

// A server that takes TLS only (force_tls) and shows a certificate the check
// refuses does not answer the plaintext connection: the TLS result stands,
// the attempt is on the row, and the reason says it did not answer in
// plaintext. No blob is asked for.
func TestPlaintext_ForceTLSBadCertificateStands(t *testing.T) {
	cert, otherPub := impostor(t)
	host, ln := startFibre(t, cert, &fakeFibre{download: func(context.Context, *fibretypes.DownloadShardRequest) (*fibretypes.DownloadShardResponse, error) {
		t.Error("DownloadShard reached a server whose certificate was refused and that takes no plaintext")
		return nil, status.Error(codes.NotFound, "")
	}})
	in := probeInput(host, otherPub)
	in.PlaintextFallback = true
	t0 := time.Now()
	m := Run(context.Background(), in, mustCoder(t), StepTimeouts{})
	if el := time.Since(t0); el > 7*time.Second {
		t.Errorf("the request took %s", el)
	}
	if m.Outcome != OutcomeIdentityFail || m.Classification != ClassIdentityMismatch {
		t.Fatalf("outcome=%s class=%s (%s), want the certificate's", m.Outcome, m.Classification, m.RawError)
	}
	if m.Plaintext == nil || !m.Plaintext.Attempted || m.Plaintext.OK || m.Plaintext.Error == "" {
		t.Fatalf("plaintext = %+v, want attempted and not answered, with its error", m.Plaintext)
	}
	if m.Download.Attempted || m.TLS.SharedWithDownload {
		t.Errorf("download = %+v", m.Download)
	}
	if m.RawError == "" || !strings.HasSuffix(m.ClassificationReason, ", and the endpoint did not answer in plaintext") {
		t.Errorf("raw error %q, reason %q", m.RawError, m.ClassificationReason)
	}
	if !shareable(m) {
		t.Error("an endpoint that failed before any blob was asked for is not shareable")
	}
	if n := ln.accepted.Load(); n != 2 {
		t.Errorf("server accepted %d connections, want 2", n)
	}

	// a certificate of the right key whose window has lapsed
	consPub, consPriv, _ := ed25519.GenerateKey(rand.Reader)
	now := time.Now()
	lapsed := fibreCert(t, consPriv, "test-chain", now.Add(-48*time.Hour), now.Add(-24*time.Hour))
	host, ln = startFibre(t, lapsed, &fakeFibre{})
	in = probeInput(host, consPub)
	in.PlaintextFallback, in.SkipDownload, in.AskReadiness = true, true, true
	m = Run(context.Background(), in, nil, StepTimeouts{})
	if m.Outcome != OutcomeIdentityFail || m.Classification != ClassIdentityExpired || !m.Identity.Stale {
		t.Fatalf("lapsed: outcome=%s class=%s identity=%+v", m.Outcome, m.Classification, m.Identity)
	}
	if m.Plaintext == nil || !m.Plaintext.Attempted || m.Plaintext.OK || m.Readiness != nil {
		t.Fatalf("lapsed: plaintext=%+v readiness=%+v", m.Plaintext, m.Readiness)
	}
	if m.ClassificationReason != "certificate is endorsed by the right consensus key but its signed validity window has lapsed, and the endpoint did not answer in plaintext" {
		t.Errorf("lapsed: reason %q", m.ClassificationReason)
	}
	if n := ln.accepted.Load(); n != 2 {
		t.Errorf("lapsed: server accepted %d connections, want 2", n)
	}
}

// A server that takes plaintext only: the handshake fails with no
// certificate seen, the plaintext connection answers, and the row is its
// answer.
func TestPlaintext_PlaintextOnlyServer(t *testing.T) {
	consPub, _, _ := ed25519.GenerateKey(rand.Reader)
	var calls atomic.Int32
	host, ln := startPlainFibre(t, notFoundFibre(&calls), nil)
	in := probeInput(host, consPub)
	in.PlaintextFallback = true
	m := Run(context.Background(), in, mustCoder(t), StepTimeouts{})
	if m.Outcome != OutcomeNotFound {
		t.Fatalf("outcome = %s (%s), want %s", m.Outcome, m.RawError, OutcomeNotFound)
	}
	if !m.TLS.Attempted || m.TLS.OK || m.TLS.Error == "" || m.Identity.Attempted {
		t.Errorf("tls=%+v identity=%+v, want a failed handshake and no certificate judged", m.TLS, m.Identity)
	}
	if m.Plaintext == nil || !m.Plaintext.OK {
		t.Fatalf("plaintext = %+v, want answered", m.Plaintext)
	}
	if n := calls.Load(); n != 1 {
		t.Errorf("DownloadShard reached the server %d times, want 1", n)
	}
	if n := ln.accepted.Load(); n != 2 {
		t.Errorf("server accepted %d connections, want 2", n)
	}
}

// Below app version 12 nothing changes: the same servers are one connection,
// the row has no plaintext field, and its outcome and reason are the ones
// rows have always had.
func TestPlaintext_BelowTwelveIsANoOp(t *testing.T) {
	cert, otherPub := impostor(t)
	var calls atomic.Int32
	for _, tc := range []struct {
		name  string
		start func(t *testing.T) (string, *countingListener)
		want  Outcome
	}{
		{"a server that takes both, another key's certificate", func(t *testing.T) (string, *countingListener) {
			return startDualFibre(t, cert, notFoundFibre(&calls), &fixedHealth{st: healthpb.HealthCheckResponse_SERVING})
		}, OutcomeIdentityFail},
		{"a server that takes TLS only, another key's certificate", func(t *testing.T) (string, *countingListener) {
			return startFibre(t, cert, notFoundFibre(&calls))
		}, OutcomeIdentityFail},
		{"a server that takes plaintext only", func(t *testing.T) (string, *countingListener) {
			return startPlainFibre(t, notFoundFibre(&calls), nil)
		}, OutcomeTLSFail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			host, ln := tc.start(t)
			in := probeInput(host, otherPub)
			m := Run(context.Background(), in, mustCoder(t), StepTimeouts{})
			if m.Outcome != tc.want || m.RawError == "" {
				t.Fatalf("outcome = %s (%q), want %s with its error", m.Outcome, m.RawError, tc.want)
			}
			if tc.want == OutcomeIdentityFail && (m.Classification != ClassIdentityMismatch || m.ClassificationReason != reasonMismatchToday) {
				t.Errorf("class = %s (%q)", m.Classification, m.ClassificationReason)
			}
			if tc.want == OutcomeTLSFail && m.Classification != ClassUnreachable {
				t.Errorf("class = %s (%q)", m.Classification, m.ClassificationReason)
			}
			if m.Plaintext != nil || carriesPlaintext(t, m) || m.Download.Attempted {
				t.Errorf("plaintext=%+v download=%+v", m.Plaintext, m.Download)
			}
			if n := ln.accepted.Load(); n != 1 {
				t.Errorf("server accepted %d connections, want 1", n)
			}

			in.SkipDownload, in.AskReadiness = true, true
			m = Run(context.Background(), in, nil, StepTimeouts{})
			if m.Outcome != tc.want || m.Plaintext != nil || carriesPlaintext(t, m) || m.Readiness != nil {
				t.Errorf("endpoint check: outcome=%s plaintext=%+v readiness=%+v", m.Outcome, m.Plaintext, m.Readiness)
			}
			if n := ln.accepted.Load(); n != 2 {
				t.Errorf("server accepted %d connections for two requests, want 2", n)
			}
		})
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("DownloadShard reached a server %d times", n)
	}
}

// The plaintext connection follows a failed handshake or certificate only.
// A lookup or a connect that failed opens nothing more, and neither does any
// other outcome, this observer's own timeout of the certificate check
// (PROBE_ERROR) among them.
func TestPlaintext_NotAfterDNSOrConnectFailure(t *testing.T) {
	consPub, _, _ := ed25519.GenerateKey(rand.Reader)
	var dials atomic.Int32
	dial := func(ctx context.Context, addr string) (net.Conn, error) {
		dials.Add(1)
		var d net.Dialer
		return d.DialContext(ctx, "tcp", addr)
	}

	in := probeInput("nowhere.example:7980", consPub)
	in.PlaintextFallback = true
	in.hooks = &netHooks{
		lookup: func(_ context.Context, host string) ([]string, error) {
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		},
		dial: dial,
	}
	m := Run(context.Background(), in, mustCoder(t), StepTimeouts{})
	if m.Outcome != OutcomeDNSFail || m.Plaintext != nil || dials.Load() != 0 {
		t.Fatalf("lookup failed: outcome=%s plaintext=%+v dials=%d", m.Outcome, m.Plaintext, dials.Load())
	}

	// a port nothing listens at
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := raw.Addr().String()
	_ = raw.Close()
	in = probeInput(closed, consPub)
	in.PlaintextFallback = true
	in.hooks = &netHooks{dial: dial}
	m = Run(context.Background(), in, mustCoder(t), StepTimeouts{TCP: 3 * time.Second})
	if m.TCP.OK || m.TLS.Attempted || m.Plaintext != nil {
		t.Fatalf("connect failed: outcome=%s tcp=%+v tls=%+v plaintext=%+v", m.Outcome, m.TCP, m.TLS, m.Plaintext)
	}
	if n := dials.Load(); n != 1 {
		t.Errorf("%d connects for a connect that failed, want 1", n)
	}
}

func TestPlaintext_OnlyAfterAFailedHandshakeOrCertificate(t *testing.T) {
	var dials atomic.Int32
	in := Input{PlaintextFallback: true, hooks: &netHooks{dial: func(context.Context, string) (net.Conn, error) {
		dials.Add(1)
		return nil, errors.New("refused")
	}}}
	to := DefaultStepTimeouts()
	for _, o := range AllOutcomes {
		if o == OutcomeTLSFail || o == OutcomeIdentityFail {
			continue
		}
		var m Measurement
		if c := plaintextLeg(context.Background(), in, to, &m, o, "127.0.0.1:1"); c != nil || m.Plaintext != nil {
			t.Errorf("%s: a plaintext connection was opened (%+v)", o, m.Plaintext)
		}
	}
	if n := dials.Load(); n != 0 {
		t.Fatalf("%d connects after outcomes that open none", n)
	}

	// and after neither of the two below the version
	in.PlaintextFallback = false
	for _, o := range []Outcome{OutcomeTLSFail, OutcomeIdentityFail} {
		var m Measurement
		if c := plaintextLeg(context.Background(), in, to, &m, o, "127.0.0.1:1"); c != nil || m.Plaintext != nil {
			t.Errorf("%s below the version: a plaintext connection was opened (%+v)", o, m.Plaintext)
		}
	}
	if n := dials.Load(); n != 0 {
		t.Fatalf("%d connects below the version", n)
	}

	// under the rule each opens one, and a connect that fails is an attempt
	// that was not answered
	in.PlaintextFallback = true
	for i, o := range []Outcome{OutcomeTLSFail, OutcomeIdentityFail} {
		var m Measurement
		c := plaintextLeg(context.Background(), in, to, &m, o, "127.0.0.1:1")
		if c != nil {
			t.Fatalf("%s: a connection came back from a connect that failed", o)
		}
		if m.Plaintext == nil || !m.Plaintext.Attempted || m.Plaintext.OK || m.Plaintext.Error != "connect: refused" {
			t.Errorf("%s: plaintext = %+v", o, m.Plaintext)
		}
		if n := dials.Load(); int(n) != i+1 {
			t.Errorf("%s: %d connects, want %d", o, n, i+1)
		}
	}

	// a request whose own time is over, or that was abandoned, opens none
	before := dials.Load()
	ended, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	abandoned, abandon := context.WithCancel(context.Background())
	abandon()
	for _, ctx := range []context.Context{ended, abandoned} {
		var m Measurement
		if c := plaintextLeg(ctx, in, to, &m, OutcomeTLSFail, "127.0.0.1:1"); c != nil || m.Plaintext != nil {
			t.Errorf("a plaintext connection was opened once the request was over (%+v)", m.Plaintext)
		}
	}
	if n := dials.Load(); n != before {
		t.Errorf("%d connects once the request was over", n-before)
	}
}

// The plaintext connection runs inside the request's own time. A server that
// takes the connect and lets the handshake run out the request's time is
// not asked in plaintext: nothing more is opened and the row has no attempt.
// The request here is shorter than the plaintext wait, so the handshake keeps
// the request's whole time (handshake.tlsDeadline is not set); a request of
// the client's length ends the handshake early instead
// (TestPlaintext_AStalledHandshakeLeavesThePlaintextConnectionItsTime).
func TestPlaintext_NotOnceTheRequestsTimeIsOver(t *testing.T) {
	down := newHangingEndpoint(t)
	consPub, _, _ := ed25519.GenerateKey(rand.Reader)
	in := probeInput(down.addr, consPub)
	in.PlaintextFallback, in.SkipDownload = true, true
	in.ClientRules, in.RequestTimeout = true, 400*time.Millisecond
	m := Run(context.Background(), in, nil, StepTimeouts{})
	if m.Outcome != OutcomeTLSFail {
		t.Fatalf("outcome = %s (%s), want %s", m.Outcome, m.RawError, OutcomeTLSFail)
	}
	if m.Plaintext != nil {
		t.Fatalf("plaintext = %+v on a request whose time was over", m.Plaintext)
	}
	// a reading's request: whichever way its time ran out, nothing more
	in.SkipDownload = false
	m = Run(context.Background(), in, mustCoder(t), StepTimeouts{})
	if m.Plaintext != nil {
		t.Fatalf("reading: plaintext = %+v on a request whose time was over (outcome %s)", m.Plaintext, m.Outcome)
	}
	time.Sleep(100 * time.Millisecond) // let the listener count what reached it
	if n := down.accepts.Load(); n != 2 {
		t.Errorf("the endpoint took %d connections for two requests, want 2", n)
	}
}

// The wait for the server's first frame is bounded: a server that takes the
// plaintext connection and says nothing is given up on within the probe's
// time or the request's, whichever is less, and a first frame that is not a
// SETTINGS frame on stream 0 is no answer.
func TestProbePlaintext(t *testing.T) {
	serve := func(t *testing.T, answer []byte) net.Conn {
		t.Helper()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ln.Close() })
		go func() {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
			preface := make([]byte, len(http2Preface))
			if _, err := io.ReadFull(c, preface); err != nil || string(preface) != http2Preface {
				return
			}
			if answer == nil {
				_, _ = io.Copy(io.Discard, c) // says nothing until the client leaves
				return
			}
			_, _ = c.Write(answer)
			_, _ = io.Copy(io.Discard, c)
		}()
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		return c
	}
	settings := []byte{0, 0, 0, 0x4, 0, 0, 0, 0, 0} // an empty SETTINGS frame on stream 0

	pc, err := probePlaintext(context.Background(), serve(t, settings))
	if err != nil {
		t.Fatalf("a SETTINGS frame was not taken as an answer: %v", err)
	}
	// the frame header is replayed to the reader, and gRPC's own preface is
	// dropped while anything after it goes out
	hdr := make([]byte, len(settings))
	if _, err := io.ReadFull(pc, hdr); err != nil || string(hdr) != string(settings) {
		t.Fatalf("read back %x (%v), want the server's frame header", hdr, err)
	}
	if n, err := pc.Write([]byte(http2Preface)); err != nil || n != len(http2Preface) || pc.skip != 0 {
		t.Fatalf("gRPC's preface: wrote %d (%v), %d left to drop", n, err, pc.skip)
	}
	if n, err := pc.Write([]byte("x")); err != nil || n != 1 {
		t.Fatalf("a write after the preface: %d (%v)", n, err)
	}

	for name, answer := range map[string][]byte{
		"a SETTINGS ACK":         {0, 0, 0, 0x4, 0x1, 0, 0, 0, 0},
		"a frame on a stream":    {0, 0, 0, 0x4, 0, 0, 0, 0, 1},
		"another frame":          {0, 0, 8, 0x6, 0, 0, 0, 0, 0},
		"an HTTP/1.1 answer":     []byte("HTTP/1.1 400 Bad Request\r\n\r\n"),
		"a TLS alert and a hang": {0x15, 0x03, 0x03, 0x00, 0x02, 0x02, 0x46},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		t0 := time.Now()
		if pc, err := probePlaintext(ctx, serve(t, answer)); err == nil {
			t.Errorf("%s was taken as an answer (%+v)", name, pc)
		}
		if el := time.Since(t0); el > 3*time.Second {
			t.Errorf("%s: gave up after %s", name, el)
		}
		cancel()
	}

	// silence: the request's time bounds the wait when it is the shorter
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	t0 := time.Now()
	if _, err := probePlaintext(ctx, serve(t, nil)); err == nil {
		t.Fatal("silence was taken as an answer")
	}
	if el := time.Since(t0); el > 3*time.Second {
		t.Fatalf("gave up on silence after %s, the request had 300ms", el)
	}
	if plaintextProbeTimeout != 5*time.Second {
		t.Fatalf("the probe waits %s, the client's is 5s", plaintextProbeTimeout)
	}
}

// The plaintext connection is opened through the request's own dialer, to
// the address the TLS connection reached, and only once that one is closed:
// a request never holds two connections to its server at a time.
func TestPlaintext_SecondDialGoesThroughTheHook(t *testing.T) {
	cert, otherPub := impostor(t)
	for _, skip := range []bool{false, true} {
		host, _ := startDualFibre(t, cert, notFoundFibre(nil), nil)
		var mu sync.Mutex
		var dialled []string
		var open, overlaps atomic.Int32
		in := probeInput(host, otherPub)
		in.PlaintextFallback, in.SkipDownload = true, skip
		in.hooks = &netHooks{dial: func(ctx context.Context, addr string) (net.Conn, error) {
			mu.Lock()
			dialled = append(dialled, addr)
			mu.Unlock()
			if open.Load() != 0 {
				overlaps.Add(1)
			}
			var d net.Dialer
			c, err := d.DialContext(ctx, "tcp", addr)
			if err != nil {
				return nil, err
			}
			open.Add(1)
			return &trackedConn{Conn: c, open: &open}, nil
		}}
		var coder *Coder
		if !skip {
			coder = mustCoder(t)
		}
		m := Run(context.Background(), in, coder, StepTimeouts{})
		if m.Plaintext == nil || !m.Plaintext.OK {
			t.Fatalf("skip download %v: plaintext = %+v (outcome %s: %s)", skip, m.Plaintext, m.Outcome, m.RawError)
		}
		mu.Lock()
		got := append([]string(nil), dialled...)
		mu.Unlock()
		if len(got) != 2 || got[0] != host || got[1] != host {
			t.Errorf("skip download %v: connects to %v, want two to %s", skip, got, host)
		}
		if n := overlaps.Load(); n != 0 {
			t.Errorf("skip download %v: the plaintext connection was opened while the TLS connection was still open", skip)
		}
		if n := open.Load(); n != 0 {
			t.Errorf("skip download %v: %d connections left open when the request ended", skip, n)
		}
	}
}

// trackedConn counts itself out of open when it is closed.
type trackedConn struct {
	net.Conn
	once sync.Once
	open *atomic.Int32
}

func (c *trackedConn) Close() error {
	c.once.Do(func() { c.open.Add(-1) })
	return c.Conn.Close()
}

// The switch is the blob's own settlement block: a publication without the
// field, or settled below app version 12, is read over TLS alone whenever it
// is read; one settled at or above it is read under the new rule.
func TestPlaintext_TheSwitchIsTheBlobsSettlementBlock(t *testing.T) {
	f := newReadFixture(t, 4, 16, []fakeVal{{rows: rowsOf(0, 4), serve: fakeServes}})
	p := readProber(t, f)
	for _, c := range []struct {
		version uint64
		want    bool
	}{{0, false}, {10, false}, {PlaintextAppVersion - 1, false}, {PlaintextAppVersion, true}, {PlaintextAppVersion + 1, true}} {
		pb := f.pub
		pb.SettlementAppVersion = c.version
		in := p.inputFor(pb, f.targets[0], SchedulePoint{}, [32]byte{}, nil, "")
		if in.PlaintextFallback != c.want {
			t.Errorf("a blob settled at app v%d: plaintext fallback %v, want %v", c.version, in.PlaintextFallback, c.want)
		}
	}
	if PlaintextAppVersion != 12 {
		t.Fatalf("PlaintextAppVersion = %d: it is a constant of the record and does not move", PlaintextAppVersion)
	}
}

// An endpoint's failure answers the validator's other waiting attempts only
// when they are read under the same rule, and the row each gets carries the
// plaintext attempt its reason is chosen from.
func TestPlaintext_AnAnswerIsSharedOnlyUnderTheSameRule(t *testing.T) {
	f := newReadFixture(t, 4, 16, []fakeVal{{rows: rowsOf(0, 4), serve: fakeServes}})
	p := readProber(t, f)
	tgt := f.targets[0]
	at := time.Now().UTC()
	job := func(hash string, version uint64) *retryJob {
		pb := f.pub
		pb.PromiseHash, pb.SettlementAppVersion = hash, version
		return &retryJob{pub: pb, target: tgt, resolved: true, attempt: 1, due: at.Add(-time.Second), cutoff: at.Add(time.Hour)}
	}
	asked := job(strings.Repeat("aa", 32), PlaintextAppVersion)
	same, below := job(strings.Repeat("bb", 32), PlaintextAppVersion+1), job(strings.Repeat("cc", 32), PlaintextAppVersion-1)
	p.retries.enqueue(same)
	p.retries.enqueue(below)

	in := p.inputFor(asked.pub, tgt, asked.point, [32]byte{}, nil, "")
	m := newMeasurement(in, at)
	m.FinishedAt = at.Add(time.Second)
	m.TCP = StepResult{Attempted: true, OK: true}
	m.TLS = TLSResult{Attempted: true, OK: true}
	m.Identity = IdentityResult{Attempted: true, Reason: string(tlsverify.ReasonSignatureInvalid), Error: "not this key"}
	m.Plaintext = &PlaintextResult{Attempted: true, DurationMS: 3, Error: "EOF"}
	m.Outcome, m.RawError = OutcomeIdentityFail, "not this key"
	classifyRow(&m)
	if !shareable(m) {
		t.Fatal("an endpoint that failed before any blob was asked for is not shareable")
	}

	got := p.sharers(context.Background(), asked, m)
	if len(got) != 1 || got[0] != same {
		t.Fatalf("shared with %d attempts, want only the one read under the same rule", len(got))
	}
	s := p.sharedRow(same, m)
	if s.Plaintext == nil || s.Plaintext == m.Plaintext || *s.Plaintext != *m.Plaintext {
		t.Fatalf("the shared row's plaintext = %+v, want a copy of %+v", s.Plaintext, m.Plaintext)
	}
	if s.Outcome != OutcomeIdentityFail || s.ClassificationReason != m.ClassificationReason ||
		!strings.HasSuffix(s.ClassificationReason, ", and the endpoint did not answer in plaintext") {
		t.Errorf("the shared row: outcome %s, reason %q, want %q", s.Outcome, s.ClassificationReason, m.ClassificationReason)
	}

	// the attempt read under the earlier rule is answered by one of its own
	older := job(strings.Repeat("dd", 32), 0)
	m.Plaintext = nil
	classifyRow(&m)
	got = p.sharers(context.Background(), older, m)
	if len(got) != 1 || got[0] != below {
		t.Fatalf("shared with %d attempts, want the one read under the earlier rule", len(got))
	}
	if s := p.sharedRow(below, m); s.Plaintext != nil || carriesPlaintext(t, s) || s.ClassificationReason != reasonMismatchToday {
		t.Errorf("the earlier rule's shared row: plaintext %+v, reason %q", s.Plaintext, s.ClassificationReason)
	}
}

// startStallingTLSFibre serves plaintext HTTP/2 on its port and takes a TLS
// connection without ever answering its ClientHello: a v12 server whose TLS
// side stalls. It returns its host:port.
func startStallingTLSFibre(t *testing.T, srv fibretypes.FibreServer) string {
	t.Helper()
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	inClear := newChanListener(raw.Addr())
	plainSrv := grpc.NewServer()
	fibretypes.RegisterFibreServer(plainSrv, srv)
	go func() { _ = plainSrv.Serve(inClear) }()
	var mu sync.Mutex
	var held []net.Conn
	go func() {
		for {
			c, err := raw.Accept()
			if err != nil {
				return
			}
			go func() {
				first := make([]byte, 1)
				if _, err := io.ReadFull(c, first); err != nil {
					_ = c.Close()
					return
				}
				if first[0] == 0x16 { // the ClientHello: never answered
					mu.Lock()
					held = append(held, c)
					mu.Unlock()
					return
				}
				select {
				case inClear.c <- &prefixConn{Conn: c, prefix: first}:
				case <-inClear.done:
					_ = c.Close()
				}
			}()
		}
	}()
	t.Cleanup(func() {
		plainSrv.Stop()
		_ = raw.Close()
		mu.Lock()
		for _, c := range held {
			_ = c.Close()
		}
		mu.Unlock()
	})
	return raw.Addr().String()
}

// Under the v12 client's rules a TLS handshake that stalls ends
// plaintextProbeTimeout before the request does, so the plaintext connection
// still gets the client's whole wait for the server's first frame. Under the
// earlier rule the handshake keeps the request's whole time, as before.
func TestPlaintext_AStalledHandshakeLeavesThePlaintextConnectionItsTime(t *testing.T) {
	consPub, _, _ := ed25519.GenerateKey(rand.Reader)
	host := startStallingTLSFibre(t, notFoundFibre(nil))
	const spare = 600 * time.Millisecond

	in := probeInput(host, consPub)
	in.PlaintextFallback, in.SkipDownload = true, true
	in.ClientRules, in.RequestTimeout = true, plaintextProbeTimeout+spare
	t0 := time.Now()
	m := Run(context.Background(), in, nil, StepTimeouts{})
	if m.Outcome != OutcomeTLSFail {
		t.Fatalf("outcome = %s (%s), want %s", m.Outcome, m.RawError, OutcomeTLSFail)
	}
	if m.Plaintext == nil || !m.Plaintext.OK {
		t.Fatalf("plaintext = %+v: a stalled handshake took the plaintext connection's time", m.Plaintext)
	}
	if el := time.Since(t0); el >= in.RequestTimeout {
		t.Errorf("the request took %s of its %s", el, in.RequestTimeout)
	}
	if m.TLS.DurationMS > (spare + 400*time.Millisecond).Milliseconds() {
		t.Errorf("the handshake ran %d ms, want it ended %s before the request's end", m.TLS.DurationMS, plaintextProbeTimeout)
	}

	// the earlier rule: the handshake has the request's whole time and no
	// plaintext connection follows
	in.PlaintextFallback, in.RequestTimeout = false, 800*time.Millisecond
	m = Run(context.Background(), in, nil, StepTimeouts{})
	if m.Outcome != OutcomeTLSFail || m.Plaintext != nil {
		t.Fatalf("earlier rule: outcome %s, plaintext %+v", m.Outcome, m.Plaintext)
	}
	if m.TLS.DurationMS < 700 {
		t.Errorf("earlier rule: the handshake ended after %d ms of the request's 800", m.TLS.DurationMS)
	}
}

// The cut applies only while it is ahead. A handshake that starts after it,
// behind a lookup or a connect that ran past it, is still made on what the
// request has left: ended at a cut already behind it, it was never tried and
// the row read as a handshake that failed.
func TestPlaintext_AHandshakeStartedAfterItsCutIsStillMade(t *testing.T) {
	consPub, consPriv, _ := ed25519.GenerateKey(rand.Reader)
	now := time.Now()
	cert := fibreCert(t, consPriv, "test-chain", now.Add(-time.Hour), now.Add(24*time.Hour))
	host, _ := startFibre(t, cert, notFoundFibre(nil))
	conn, err := net.Dial("tcp", host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	hs := newHandshake(probeInput(host, consPub), StepTimeouts{}.withDefaults())
	hs.tlsDeadline = time.Now().Add(-time.Second)
	tc, err := hs.run(ctx, conn)
	if err != nil || tc == nil {
		t.Fatalf("a handshake that started after its cut was not made: %v", err)
	}
	if tr, id := hs.results(); !tr.OK || !id.OK {
		t.Fatalf("tls = %+v, identity = %+v", tr, id)
	}
	if _, _, failed := hs.failure(); failed {
		t.Fatal("the handshake is filed as failed")
	}
}
