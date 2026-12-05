// observer-heartbeat runs the reachability probe: every interval it dials
// every bonded validator's registered Fibre endpoint (DNS, TCP, TLS 1.3, consensus-key identity)
// and stops there; no DownloadShard, about 3 KB per validator. It is what the
// network overview's "reachable now" and "TLS identity" columns are built
// from on days when a validator has no assignment to probe.
//
// celestia-app v12's Fibre client connects in plaintext first and never sees
// the certificate. That path comes with the v12 Fibre binaries; the heartbeat
// switches to it at app version 12 (probe.PlaintextAppVersion). The chain's
// app version is read once per round, and while it is at or above 12 an
// endpoint whose handshake or certificate failed with TCP connected is asked
// once more on one new plaintext connection, opened after the first is closed
// (probe.Input.PlaintextFallback). Below 12 no such connection is opened and
// every record is what it was.
//
// Output: <data-dir>/reachability.jsonl, one probe.Measurement per line with
// an empty promise_hash and schedule_label "heartbeat". observer-collector
// ingests it into the reachability table.
package main

import (
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"sync"
	"syscall"
	"time"

	"github.com/cosmos/cosmos-sdk/types/bech32"

	assign "github.com/plsgiveup/fibre/fibre-assign"
	"github.com/plsgiveup/fibre/fibre-sentinel/internal/probe"
	"github.com/plsgiveup/fibre/fibre-sentinel/internal/record"
	"github.com/plsgiveup/fibre/fibre-sentinel/internal/scan"
	"github.com/plsgiveup/fibre/fibre-sentinel/internal/status"
)

func main() {
	var (
		rpc      = flag.String("rpc", "http://127.0.0.1:26657", "CometBFT RPC endpoint")
		dataDir  = flag.String("data-dir", "./sentinel-data", "reachability.jsonl is written here")
		vantage  = flag.String("vantage", "local", "vantage name recorded on every measurement")
		interval = flag.Duration("interval", 5*time.Minute, "how often every registered endpoint is dialled")
		once     = flag.Bool("once", false, "one round, then exit")
		rpcTO    = flag.Duration("rpc-timeout", 15*time.Second, "per-RPC-call timeout")
		dnsTO    = flag.Duration("dns-timeout", 5*time.Second, "")
		tcpTO    = flag.Duration("tcp-timeout", 5*time.Second, "")
		tlsTO    = flag.Duration("tls-timeout", 10*time.Second, "")
		newEvery = flag.Duration("new-every", 30*time.Second, "how often, between rounds, to read the registry for an endpoint registered or moved since the last read, which is dialled then rather than at the next round, and to dial again an endpoint that was down at its last check (0 = only at rounds)")
		parallel = flag.Int("parallel", 16, "handshakes in flight at once; one TLS handshake per endpoint per round either way")
		logLines = flag.Int("log-ring", 300, "log lines kept in memory for the crash dump")
	)
	flag.Parse()

	log := scan.NewLogger(*logLines)
	chain, err := scan.NewChain(*rpc, *rpcTO, log)
	if err != nil {
		log.Fatalf("rpc client: %v", err)
	}
	if err := os.MkdirAll(*dataDir, 0o755); err != nil {
		log.Fatalf("mkdir: %v", err)
	}
	// Appended through record.Appender: observer-archive may rotate the file,
	// and the appender follows it to the new one without losing a line.
	out, cut, err := openOutput(filepath.Join(*dataDir, "reachability.jsonl"))
	if err != nil {
		log.Fatalf("open output: %v", err)
	}
	defer out.Close()
	if cut > 0 {
		log.Printf("reachability.jsonl: cut %d bytes of a torn final line", cut)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	timeouts := probe.StepTimeouts{DNS: *dnsTO, TCP: *tcpTO, TLS: *tlsTO}
	// Run bounds every step of a request, the connect as a whole too; this
	// bounds the request, so that no endpoint can hold a round past it. A
	// request it cuts short is recorded as this observer's own gap
	// (PROBE_ERROR, "probe abandoned"). Under the rule of app version 12 a
	// request may open one plaintext connection more, and its bound has the
	// room for it.
	perRequest, perRequestPlain := requestBound(timeouts, false), requestBound(timeouts, true)

	st := status.New(*dataDir, "heartbeat", *vantage, status.BuildRevision())
	cfg := map[string]any{}
	flag.VisitAll(func(f *flag.Flag) { cfg[f.Name] = f.Value.String() })
	st.RecordRuns(cfg)
	st.Start()
	defer st.Stop("exit")
	// A round every -interval, and two minutes for the round itself: a
	// round over every endpoint, a third of them timing out, takes about
	// that. /v1/health fails the heartbeat once its last completed round is
	// a few of these old.
	st.Set(status.CadenceKey, int((*interval+2*time.Minute)/time.Second))

	// The chain's app version, read once per round (round) and used by every
	// dial until the next, the retries between rounds (fresh) too: the rules
	// of celestia-app v12's Fibre client apply from it. At or above
	// scan.V12ClientAppVersion a host not in the canonical host:port form is
	// not dialled (probe.Input.CanonicalHost), as that client dials none, and
	// at or above probe.PlaintextAppVersion a check whose handshake or
	// certificate fails asks once more in plaintext. A read that fails keeps
	// the last value. Until one has succeeded (versionRead) the round runs
	// under the earlier client's rules, as every round before v12, and the
	// next round reads again: a chain still on app version 11 never sees a
	// round fail that the validator-set read would have passed.
	var (
		appVersion  uint64
		versionRead bool
	)

	// dial runs the handshakes of provs at tip and appends each measurement
	// to reachability.jsonl; it returns how many it wrote, how many of those
	// were reachable, and whether each provider dialled was reachable, by
	// consensus address. With onlyUp it writes and logs only the reachable
	// ones (the retry of endpoints that were down, in fresh). Only the read
	// of the validator set can fail it. Its checks run under the rules of
	// the app version the round read.
	dial := func(chainID string, tip int64, provs []scan.FibreProvider, onlyUp bool) (n, ok int, up map[string]bool, err error) {
		members, err := chain.ValidatorSet(ctx, tip)
		if err != nil {
			return 0, 0, nil, fmt.Errorf("validator set h=%d: %w", tip, err)
		}
		canonical := appVersion >= scan.V12ClientAppVersion
		up = make(map[string]bool, len(provs))
		keyByHex := map[string]ed25519.PublicKey{}
		for _, m := range members {
			if len(m.PubKey) == ed25519.PublicKeySize {
				keyByHex[hex.EncodeToString(m.Address)] = ed25519.PublicKey(m.PubKey)
			}
		}
		sort.Slice(provs, func(i, j int) bool { return provs[i].ConsAddressBech32 < provs[j].ConsAddressBech32 })
		scheduled := time.Now().UTC().Truncate(time.Second)
		// whether this dial runs under the rule of app version 12
		plain := appVersion >= probe.PlaintextAppVersion
		// Handshakes run a bounded number at a time. Done one after another,
		// a round over eighty endpoints with a third of them timing out took
		// longer than the interval, the ticker dropped ticks, and the "every
		// five minutes" on the dashboard was not true. Writes stay serialised
		// so this run never leaves a half record for its next write to land
		// after; a half record a crash or a full disk left is cut when the
		// next run opens the file (openOutput).
		var (
			mu  sync.Mutex
			wg  sync.WaitGroup
			sem = make(chan struct{}, *parallel)
		)
		for _, pr := range provs {
			if ctx.Err() != nil {
				break
			}
			_, raw, err := bech32.DecodeAndConvert(pr.ConsAddressBech32)
			if err != nil || len(raw) != 20 {
				log.Printf("bad consensus address %q: %v", pr.ConsAddressBech32, err)
				continue
			}
			addrHex := hex.EncodeToString(raw)
			var a [20]byte
			copy(a[:], raw)
			in := probe.Input{
				Vantage: *vantage, ChainID: chainID,
				Target:        probe.Target{Address: a, AddressHex: addrHex, PubKey: keyByHex[addrHex], Host: pr.Host},
				CanonicalHost: canonical,
				SchedulePoint: probe.SchedulePoint{At: scheduled, Label: "heartbeat", Phase: probe.PhasePost},
				SkipDownload:  true,
				// and, once the identity is verified, whether it is ready to
				// take uploads, on the same connection
				AskReadiness: true,
			}
			bound := perRequest
			if plain {
				// The rule of app version 12: one plaintext connection after
				// a handshake or a certificate that failed, the readiness
				// question on whichever connection answered, and the version
				// the check ran under stamped on its row. Below it the input
				// and the row are what they were.
				in.PlaintextFallback = true
				in.Observer = probe.ObserverInfo{Build: status.BuildRevision(), AssignPin: assign.PinnedCelestiaAppCommit, AppVersion: appVersion}
				bound = perRequestPlain
			}
			wg.Add(1)
			sem <- struct{}{}
			go func(in probe.Input, cons, host string, bound time.Duration) {
				defer wg.Done()
				defer func() { <-sem }()
				rctx, cancel := context.WithTimeout(ctx, bound)
				m := probe.Run(rctx, in, nil, timeouts)
				cancel()
				m.ValidatorSetHeight = tip
				// Reached: TLS with the validator's certificate, or, from
				// app version 12, an answer in plaintext. The row's outcome
				// stays the TLS connection's either way.
				reached := m.Outcome == probe.OutcomeReachable || (m.Plaintext != nil && m.Plaintext.OK)
				mu.Lock()
				defer mu.Unlock()
				up[cons] = reached
				if onlyUp && !reached {
					return
				}
				b, err := json.Marshal(m)
				if err != nil {
					log.Fatalf("marshal: %v", err)
				}
				// one write + fsync per record, like the prober's store
				if _, err := out.Write(append(b, '\n')); err != nil {
					log.Fatalf("write: %v", err)
				}
				if err := out.Sync(); err != nil {
					log.Fatalf("sync: %v", err)
				}
				n++
				if reached {
					ok++
				}
				log.Printf("%s %s -> %s (%d ms)", cons[:20], host, m.Outcome, m.TotalDurationMS)
			}(in, pr.ConsAddressBech32, pr.Host, bound)
		}
		wg.Wait()
		return n, ok, up, nil
	}

	// the registry as the heartbeat last dialled it, each provider's host by
	// its consensus address; nil until the first round has dialled it
	var known map[string]string
	// down: the endpoints whose last check did not reach them, by consensus
	// address, at the host checked. back: those of them a retry between
	// rounds reached again; each already has its row for this round, so the
	// next round leaves it out (fresh).
	down, back := map[string]string{}, map[string]string{}

	// A round the chain side refuses writes nothing to reachability.jsonl:
	// there is no validator to attribute a row to. The status file is where
	// the failure goes, dated, so the gap in the file has an explanation.
	// It says whether it completed: a round that did not is tried again
	// before the next one is due (below).
	inactiveLogged := false
	round := func() bool {
		chainID, tip, err := chain.Status(ctx)
		if err != nil {
			log.Printf("status: %v", err)
			st.Error(fmt.Sprintf("status: %v", err))
			return false
		}
		// The app version the round's checks run under. A read that fails
		// never fails the round: once one has succeeded the last value
		// stands, and before that the round runs under the earlier client's
		// rules, as before v12, and the next round reads again. (On a chain
		// already at 12 or above such a round's rows lack the plaintext
		// answer; the next round's read puts it back.)
		if v, err := chain.AppVersion(ctx); err == nil {
			appVersion, versionRead = v, true
		} else if !versionRead {
			log.Printf("app version: %v; checking hosts under the earlier client's rules until a read succeeds", err)
		} else {
			log.Printf("app version: %v; checking hosts under app version %d's rules, as last read", err, appVersion)
		}
		provs, err := chain.BondedFibreProviders(ctx)
		if err != nil {
			if scan.IsModuleInactive(err) {
				// Before the chain runs app version 10 there is no
				// registry to dial: a round with nothing to do, not a
				// failure. The scanner treats the same answer the same
				// way, and the site says Fibre is not live; a "degraded"
				// banner over that would contradict it.
				if !inactiveLogged {
					log.Printf("x/valaddr is not active on this chain yet (%v); nothing to dial until the v10 upgrade, checking every round", err)
					inactiveLogged = true
				}
				st.OK()
				return true
			}
			log.Printf("providers: %v", err)
			st.Error(fmt.Sprintf("providers: %v", err))
			return false
		}
		inactiveLogged = false
		var todo []scan.FibreProvider
		for _, pr := range provs {
			if h, ok := back[pr.ConsAddressBech32]; !ok || h != pr.Host {
				todo = append(todo, pr)
			}
		}
		skipped := len(provs) - len(todo)
		n, ok, up, err := dial(chainID, tip, todo, false)
		if err != nil {
			log.Printf("%v", err)
			st.Error(err.Error())
			return false
		}
		known = hostsOf(provs)
		down, back = map[string]string{}, map[string]string{}
		for _, pr := range todo {
			if r, seen := up[pr.ConsAddressBech32]; seen && !r {
				down[pr.ConsAddressBech32] = pr.Host
			}
		}

		if skipped > 0 {
			log.Printf("round done: h=%d registered=%d probed=%d reachable=%d, %d left out: reached again since the last round", tip, len(provs), n, ok, skipped)
		} else {
			log.Printf("round done: h=%d registered=%d probed=%d reachable=%d", tip, len(provs), n, ok)
		}
		st.OK()
		st.Progress(tip)
		st.Set("registered", len(provs))
		st.Set("reachable", ok+skipped)
		return true
	}

	// A Fibre provider that registers, or moves to another host, is dialled
	// as soon as the registry shows it rather than at the next round, up to
	// an -interval later: between rounds the registry is read every
	// -new-every, and only the endpoints not as the last read had them are
	// dialled. Their rows are like a round's, at the time they were dialled.
	// A read or a dial that fails is left to the next read, and to the
	// round, which reports failures.
	//
	// An endpoint that was down at its last check is dialled again at each
	// read too, so that one put right shows as reachable within a read
	// rather than at the next round. Only the try that reaches it is
	// written, and the next round leaves that endpoint out: each endpoint
	// still gets one row a round, so the retries put no extra weight on the
	// share of checks that reached it, which is what the site shows.
	fresh := func() {
		if known == nil {
			return
		}
		provs, err := chain.BondedFibreProviders(ctx)
		if err != nil {
			return
		}
		var add, again []scan.FibreProvider
		for _, pr := range provs {
			switch c := pr.ConsAddressBech32; {
			case known[c] != pr.Host:
				add = append(add, pr)
			case down[c] == pr.Host:
				again = append(again, pr)
			}
		}
		if len(add)+len(again) == 0 {
			known = hostsOf(provs)
			return
		}
		chainID, tip, err := chain.Status(ctx)
		if err != nil {
			return
		}
		if len(add) > 0 {
			n, ok, up, err := dial(chainID, tip, add, false)
			if err != nil {
				log.Printf("new endpoints: %v", err)
				return
			}
			for _, pr := range add {
				c := pr.ConsAddressBech32
				if r, seen := up[c]; seen && !r {
					down[c] = pr.Host
				} else {
					delete(down, c)
				}
			}
			log.Printf("new endpoints: h=%d probed=%d reachable=%d", tip, n, ok)
		}
		if len(again) > 0 {
			if n, _, up, err := dial(chainID, tip, again, true); err == nil {
				for _, pr := range again {
					if up[pr.ConsAddressBech32] {
						delete(down, pr.ConsAddressBech32)
						back[pr.ConsAddressBech32] = pr.Host
					}
				}
				if n > 0 {
					log.Printf("reached again: h=%d %d of the %d down", tip, n, len(again))
				}
			}
		}
		known = hostsOf(provs)
	}

	// A round the chain side refused (the node restarting, an RPC call timed
	// out) wrote no row for any endpoint. Left to the next tick that is an
	// -interval without one; it is run again at each -new-every read until
	// one completes, and the ticks go on as they were.
	missed := !round()
	if *once {
		return
	}
	tick := time.NewTicker(*interval)
	defer tick.Stop()
	var freshTick <-chan time.Time
	if *newEvery > 0 {
		t := time.NewTicker(*newEvery)
		defer t.Stop()
		freshTick = t.C
	}
	for {
		select {
		case <-ctx.Done():
			log.Printf("stopped (signal)")
			st.Stop("signal")
			return
		case <-tick.C:
			missed = !round()
		case <-freshTick:
			if missed {
				missed = !round()
			} else {
				fresh()
			}
		}
	}
}

// hostsOf is a read of the registry as the heartbeat keeps it: each
// provider's host by its consensus address.
func hostsOf(provs []scan.FibreProvider) map[string]string {
	m := make(map[string]string, len(provs))
	for _, pr := range provs {
		m[pr.ConsAddressBech32] = pr.Host
	}
	return m
}

// openOutput opens the heartbeat's file for append, after cutting off it a
// final line a crash or a full disk left half written (record.RepairTail),
// as the prober and the scanner do with theirs. Left in place, the first
// record of this run would be glued onto the fragment, and the collector
// would step over the line and lose the record with it. cut is how many
// bytes went.
func openOutput(path string) (out *record.Appender, cut int64, err error) {
	cut, err = record.RepairTail(path)
	if err != nil {
		return nil, 0, fmt.Errorf("repair %s: %w", path, err)
	}
	out, err = record.OpenAppender(path)
	if err != nil {
		return nil, cut, err
	}
	return out, cut, nil
}

// requestBound is the most one heartbeat request may take: its lookup, its
// connect, its handshake with the identity check inside it and its readiness
// question, each at its bound (probe.DefaultStepTimeouts' where to sets none,
// as probe.Run takes it), and five seconds more. With plaintext, the rule of
// app version 12, it has room for the one plaintext connection a failed
// handshake or certificate is followed by: one more connect at its bound,
// and the five seconds a client waits for the server's first frame.
func requestBound(to probe.StepTimeouts, plaintext bool) time.Duration {
	d := probe.DefaultStepTimeouts()
	sum := 5 * time.Second
	for _, s := range [][2]time.Duration{{to.DNS, d.DNS}, {to.TCP, d.TCP}, {to.TLS, d.TLS}, {to.Identity, d.Identity}, {to.Health, d.Health}} {
		if s[0] > 0 {
			sum += s[0]
		} else {
			sum += s[1]
		}
	}
	if plaintext {
		if to.TCP > 0 {
			sum += to.TCP
		} else {
			sum += d.TCP
		}
		sum += plaintextWait
	}
	return sum
}

// plaintextWait is how long the plaintext connection waits for the server's
// first frame: the Fibre client's own bound (probe's plaintextProbeTimeout).
const plaintextWait = 5 * time.Second

var _ = fmt.Sprintf
