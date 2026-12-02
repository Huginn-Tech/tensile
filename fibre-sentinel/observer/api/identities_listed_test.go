package api_test

import (
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/plsgiveup/fibre/fibre-sentinel/internal/probe"
	"github.com/plsgiveup/fibre/fibre-sentinel/internal/scan"
	"github.com/plsgiveup/fibre/fibre-sentinel/observer/store"
)

// The collector stores every validator the staking module lists, bonded or
// not, under one updated_at per poll, and never deletes a row. A row the
// latest poll did not refresh is a consensus key the module no longer
// lists: here B, whose operator was created again under the new key C, and
// D, removed once it had unbonded fully. Read as stored, B's last listing
// put its frozen stake on the list as the chain's word now, counted its
// operator as bonded twice beside C, and made C's moniker look shared, so
// x/signal's answer for it was left unattributed. Both now read as
// unbonded, not jailed, with no voting power, wherever something measured
// of them puts them on the list, and C's signal is its own.
func TestAnIdentityTheStakingModuleNoLongerListsIsNotBonded(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "observer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Now().UTC().Truncate(time.Second)
	poll1, poll2 := now.Add(-2*time.Hour), now.Add(-time.Minute)
	a, b, c, d := strings.Repeat("a8", 20), strings.Repeat("b8", 20), strings.Repeat("c8", 20), strings.Repeat("d8", 20)
	opA, opB, opD := valoperOf(t, 0xe7), valoperOf(t, 0xe8), valoperOf(t, 0xe9)

	// B and D were assigned rows of a blob and read on it while listed, so
	// something measured keeps them on the list. insertReading assigns
	// every validator voting power 10.
	created, msu := now.Add(-3*time.Hour), now.Add(-30*time.Minute)
	insertReading(t, st, "gone1", created, msu, 2, probe.EndReadLabel, msu.Add(-10*time.Minute), []endVal{
		{addr: b, rows: 2, w: ok},
		{addr: d, rows: 2, w: ok},
	})
	// The first poll lists A, B and D; the second lists A and C, B's
	// operator under a new consensus key, and no longer B or D.
	if _, err := st.UpsertValidatorIdentities([]scan.ValidatorIdentity{
		{ConsAddressHex: a, OperatorAddress: opA, Moniker: "alpha", Tokens: "300000000", Status: "BOND_STATUS_BONDED"},
		{ConsAddressHex: b, OperatorAddress: opB, Moniker: "again", Tokens: "200000000", Status: "BOND_STATUS_BONDED"},
		{ConsAddressHex: d, OperatorAddress: opD, Moniker: "delta", Tokens: "5000000", Jailed: true, Status: "BOND_STATUS_UNBONDING"},
	}, poll1); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertValidatorIdentities([]scan.ValidatorIdentity{
		{ConsAddressHex: a, OperatorAddress: opA, Moniker: "alpha", Tokens: "300000000", Status: "BOND_STATUS_BONDED"},
		{ConsAddressHex: c, OperatorAddress: opB, Moniker: "again", Tokens: "250000000", Status: "BOND_STATUS_BONDED"},
	}, poll2); err != nil {
		t.Fatal(err)
	}
	// x/signal is being published: alpha has not signalled, everyone else
	// has. A moniker two bonded validators share is left unattributed.
	for k, v := range map[string]string{"fibre_active": "no", "signal_version": "10", "signal_missing": `["alpha"]`} {
		if err := st.SetMeta(k, v, now); err != nil {
			t.Fatal(err)
		}
	}
	ts := httptestServer(t, st)

	type row struct {
		Address     string `json:"address"`
		Operator    string `json:"operator_address"`
		BondStatus  string `json:"bond_status"`
		Jailed      bool   `json:"jailed"`
		VotingPower int64  `json:"voting_power"`
		Signaled    *bool  `json:"signaled_upgrade"`
	}
	want := map[string]row{
		a: {Address: a, Operator: opA, BondStatus: "BOND_STATUS_BONDED", VotingPower: 300},
		c: {Address: c, Operator: opB, BondStatus: "BOND_STATUS_BONDED", VotingPower: 250},
		// neither the frozen 200 nor the assignment's 10; and the operator
		// address goes to C alone, as before
		b: {Address: b, BondStatus: "BOND_STATUS_UNBONDED", VotingPower: 0},
		d: {Address: d, Operator: opD, BondStatus: "BOND_STATUS_UNBONDED", VotingPower: 0},
	}
	// C's moniker is its own among the validators listed as bonded now;
	// the unbonded carry no signal.
	signaled := map[string]string{a: "false", c: "true", b: "none", d: "none"}
	check := func(what string, r row) {
		t.Helper()
		w := want[r.Address]
		if r.Operator != w.Operator || r.BondStatus != w.BondStatus || r.Jailed || r.VotingPower != w.VotingPower {
			t.Errorf("%s: %s is %+v, want %s, not jailed, voting_power %d, operator_address %q",
				what, r.Address, r, w.BondStatus, w.VotingPower, w.Operator)
		}
		got := "none"
		if r.Signaled != nil {
			got = strconv.FormatBool(*r.Signaled)
		}
		if got != signaled[r.Address] {
			t.Errorf("%s: %s carries signaled_upgrade %s, want %s", what, r.Address, got, signaled[r.Address])
		}
	}

	for _, path := range []string{"/v1/validators", "/v1/validators?window=all"} {
		var list struct {
			Validators []row `json:"validators"`
		}
		if code := get(t, ts, path, &list); code != 200 {
			t.Fatalf("%s: %d", path, code)
		}
		seen, bonded := map[string]bool{}, 0
		for _, r := range list.Validators {
			if _, mine := want[r.Address]; !mine {
				t.Fatalf("%s: a row of %s, which the fixture never wrote", path, r.Address)
			}
			seen[r.Address] = true
			if r.BondStatus == "BOND_STATUS_BONDED" {
				bonded++
			}
			check(path, r)
		}
		if len(seen) != len(want) || bonded != 2 {
			t.Errorf("%s: rows of %v, %d of them bonded; want all four, two bonded (A and C)", path, seen, bonded)
		}
	}

	// each validator's page and status say the same
	for addr := range want {
		var one struct {
			Validator row `json:"validator"`
		}
		if code := get(t, ts, "/v1/validators/"+addr, &one); code != 200 {
			t.Fatalf("validator %s: %d", addr, code)
		}
		check("page", one.Validator)
		var status struct {
			BondStatus string `json:"bond_status"`
			Jailed     bool   `json:"jailed"`
		}
		if code := get(t, ts, "/v1/validators/"+addr+"/status?window=all", &status); code != 200 {
			t.Fatalf("status of %s: %d", addr, code)
		}
		if status.BondStatus != want[addr].BondStatus || status.Jailed {
			t.Errorf("status: %s is %+v, want %s and not jailed", addr, status, want[addr].BondStatus)
		}
	}
}

// A validator's feed refuses an address by the rule its page and its
// /status refuse it by (validatorKnown), so the three answer alike. The feed
// used to look for anything at all on record: any identity row, whatever its
// status and whether the latest poll still listed it, and any host
// registration. An older consensus key with only its registrations, and an
// unbonded validator with nothing measured, had a feed and no page; a key
// with nothing but an assignment had a page and no feed.
func TestAValidatorFeedAnswersLikeItsPage(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "observer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Now().UTC().Truncate(time.Second)
	poll1, poll2 := now.Add(-2*time.Hour), now.Add(-time.Minute)
	// older is the key of opO the first poll listed and the second no longer
	// does, newer the key it was created again under; unbonded is listed by
	// the latest poll as unbonded; assigned and registered are in no poll.
	older, newer, unbonded := strings.Repeat("e1", 20), strings.Repeat("e2", 20), strings.Repeat("e3", 20)
	assigned, registered := strings.Repeat("e4", 20), strings.Repeat("e5", 20)
	opO, opU := valoperOf(t, 0xea), valoperOf(t, 0xeb)

	// Each poll stamps every row it writes with its own updated_at, given
	// here, so the second poll is the table's newest and older is not in it.
	if _, err := st.UpsertValidatorIdentities([]scan.ValidatorIdentity{
		{ConsAddressHex: older, OperatorAddress: opO, Moniker: "omega", Tokens: "200000000", Status: "BOND_STATUS_BONDED"},
	}, poll1); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertValidatorIdentities([]scan.ValidatorIdentity{
		{ConsAddressHex: newer, OperatorAddress: opO, Moniker: "omega", Tokens: "250000000", Status: "BOND_STATUS_BONDED"},
		{ConsAddressHex: unbonded, OperatorAddress: opU, Moniker: "upsilon", Tokens: "1000000", Status: "BOND_STATUS_UNBONDED"},
	}, poll2); err != nil {
		t.Fatal(err)
	}
	// The older key registered a Fibre host on chain (set_fibre_provider_info)
	// while it was listed, and so did a key no poll has listed; neither has
	// anything measured.
	for i, addr := range []string{older, registered} {
		if _, err := st.ReplayHostEvent(scan.HostEvent{
			HostEntry: scan.HostEntry{FromHeight: int64(280 + i), FromTxIndex: 1, ConsAddress: addr, Host: addr[:8] + ".example:7980", Source: scan.HostFromEvent},
			Time:      now.Add(-90 * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}
	// assigned was assigned rows of a blob and never read on it: no probe,
	// no heartbeat, no identity.
	created, msu := now.Add(-3*time.Hour), now.Add(-30*time.Minute)
	insertReading(t, st, "feedpage1", created, msu, 2, probe.EndReadLabel, msu.Add(-10*time.Minute), []endVal{
		{addr: assigned, rows: 2, unasked: true},
	})
	// A server of its own: its feeds are cached under its own feedID, so
	// none built by another test is served here, and none of these is
	// served to another.
	ts := httptestServer(t, st)

	for _, c := range []struct {
		addr, what string
		want       int
	}{
		{older, "an older key with only its registrations", 404},
		{registered, "a key no poll listed with only its registration", 404},
		{unbonded, "an unbonded validator with nothing measured", 404},
		{assigned, "a key with nothing but an assignment", 200},
		{newer, "a bonded validator", 200},
	} {
		for _, path := range []string{
			"/v1/validators/" + c.addr,
			"/v1/validators/" + c.addr + "/status?window=all",
			"/v1/validators/" + c.addr + "/feed.atom",
		} {
			if code := get(t, ts, path, nil); code != c.want {
				t.Errorf("%s (%s): %d, want %d like its page", path, c.what, code, c.want)
			}
		}
	}
}
