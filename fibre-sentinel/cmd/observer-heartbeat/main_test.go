package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/plsgiveup/fibre/fibre-sentinel/internal/probe"
)

// A heartbeat that stopped mid-write (a full disk, a crash) left half a
// record at the end of its file. The next run cuts it before it appends, so
// its first record is a line of its own, not glued onto the fragment and
// lost with it when the collector steps over the line.
func TestTheNextRunCutsATornTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "reachability.jsonl")
	if err := os.WriteFile(path, []byte("{\"vantage\":\"a\"}\n{\"vantage\":\"b\",\"sche"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, cut, err := openOutput(path)
	if err != nil {
		t.Fatal(err)
	}
	if cut == 0 {
		t.Fatal("the torn tail was not cut")
	}
	if _, err := out.Write([]byte("{\"vantage\":\"c\"}\n")); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(b); got != "{\"vantage\":\"a\"}\n{\"vantage\":\"c\"}\n" {
		t.Fatalf("the file reads %q", got)
	}

	// A first start, with no file yet, opens one.
	out, cut, err = openOutput(filepath.Join(t.TempDir(), "reachability.jsonl"))
	if err != nil || cut != 0 {
		t.Fatalf("a new file: cut %d, %v", cut, err)
	}
	out.Close()
}

// One request is bounded as a whole: its steps' bounds and a few seconds,
// the identity check's and the readiness question's at probe's defaults when
// the heartbeat sets none. Under the rule of app version 12 the bound has
// room for the one plaintext connection besides: one more connect at its
// bound and the five seconds a client waits for the server's first frame;
// below it the bound is what it was.
func TestARequestIsBoundedAsAWhole(t *testing.T) {
	to := probe.StepTimeouts{DNS: 5 * time.Second, TCP: 7 * time.Second, TLS: 10 * time.Second}
	want := 22*time.Second + probe.DefaultStepTimeouts().Identity + probe.DefaultStepTimeouts().Health + 5*time.Second
	if got := requestBound(to, false); got != want {
		t.Fatalf("bound %s, want %s", got, want)
	}
	if got := requestBound(to, true); got != want+7*time.Second+5*time.Second {
		t.Fatalf("bound with a plaintext connection %s, want %s", got, want+12*time.Second)
	}
	// the connect's bound at probe's default when the heartbeat sets none
	to.TCP = 0
	if got, base := requestBound(to, true), requestBound(to, false); got != base+probe.DefaultStepTimeouts().TCP+5*time.Second {
		t.Fatalf("bound with a plaintext connection %s over %s", got, base)
	}
	if probe.PlaintextAppVersion != 12 {
		t.Fatalf("the rule starts at app version %d, want 12", probe.PlaintextAppVersion)
	}
}
