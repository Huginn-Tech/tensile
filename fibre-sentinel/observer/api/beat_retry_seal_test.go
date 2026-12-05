package api

import (
	"context"
	"math"
	"math/rand/v2"
	"testing"
	"time"
)

// TestARetryStoredAfterItsDayWasSealedDropsTheDay: a failed heartbeat
// counts as reached by a retry of its own day (rollup.BeatRetried), so a
// retry that reaches the store after that day was sealed changes the day's
// figures. The sim writes one (plan: the flaky validator's check on day 1 at
// 12:03:00, its retry 20 s on stored a day and a half later). It is a new
// row of this vantage on that day, so the catch-up drops the day, as it
// does for any; the sealer seals it again with the check reached, and every
// figure is still the shipped statements'.
func TestARetryStoredAfterItsDayWasSealedDropsTheDay(t *testing.T) {
	skipUnderRace(t)
	t.Parallel()
	cfg := defaultSimConfig(811)
	cfg.perDay, cfg.days, cfg.vals = 12, 5, 8
	s := newSim(t, cfg)
	s.plan()
	var flaky string
	for _, v := range s.vals {
		if v.beh == "flaky" {
			flaky = v.addr
		}
	}
	if flaky == "" {
		t.Fatal("the sim has no flaky validator")
	}
	day1 := s.t0.Add(24 * time.Hour)
	d := day1.Format(dayLayout)
	stored := day1.Add(12*time.Hour + 3*time.Minute + 36*time.Hour) // when plan writes the retry
	srv := s.openAPI()
	ctx := context.Background()
	rng := rand.New(rand.NewPCG(811, 1))
	for at := s.t0.Add(time.Hour); at.Before(stored); at = at.Add(3 * time.Hour) {
		s.advance(at)
		s.pass()
		if _, err := srv.sealDue(ctx, math.MaxInt); err != nil {
			t.Fatal(err)
		}
	}
	part := func() rowPart {
		srv.parts.mu.Lock()
		defer srv.parts.mu.Unlock()
		rd := srv.parts.cur.rows[d]
		if rd == nil || rd.Vals[flaky] == nil {
			t.Fatalf("row day %s is not sealed with the flaky validator's heartbeats", d)
		}
		return *rd.Vals[flaky]
	}
	before := part()
	s.compare(srv, rng, 0, "before the retry is stored")

	s.advance(stored.Add(time.Minute))
	s.pass()
	catchUpNow(t, srv)
	if sealedRow(srv, d) {
		t.Fatalf("row day %s, sealed before its retry was stored, is still sealed", d)
	}
	s.compare(srv, rng, 0, "the retry stored")
	if _, err := srv.sealDue(ctx, math.MaxInt); err != nil {
		t.Fatal(err)
	}
	after := part()
	// the retry itself, and the check it counts as reached
	if after.Beats != before.Beats+1 || after.Up != before.Up+2 || after.IdentUp != before.IdentUp+2 || after.Answered != before.Answered+2 {
		t.Errorf("row day %s: beats %d up %d endorsed %d answered %d, then %d %d %d %d: want one more beat and two more reached",
			d, before.Beats, before.Up, before.IdentUp, before.Answered, after.Beats, after.Up, after.IdentUp, after.Answered)
	}
	t.Logf("%s", s.compare(srv, rng, 0, "sealed again"))
}
