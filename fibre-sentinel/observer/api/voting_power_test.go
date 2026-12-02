package api_test

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/plsgiveup/fibre/fibre-sentinel/internal/probe"
	"github.com/plsgiveup/fibre/fibre-sentinel/internal/scan"
	"github.com/plsgiveup/fibre/fibre-sentinel/observer/store"
)

// A validator's voting power is the staking module's, as of the collector's
// last poll, and not its latest assignment's: with weeks between blobs the
// assignment holds the stake of weeks ago, and every explorer disagreed with
// the list. The assignment's power stays only where the staking module gives
// none (no tokens, or none that parse; zero tokens are the chain's zero), and
// a blob keeps the power its own shard split was computed from.
func TestVotingPowerIsTheStakingModulesOverTheLatestAssignment(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "observer.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	now := time.Now().UTC().Truncate(time.Second)
	created, msu := now.Add(-2*time.Hour), now.Add(-30*time.Minute)
	at := msu.Add(-10 * time.Minute)
	live, none, zero := strings.Repeat("a7", 20), strings.Repeat("b7", 20), strings.Repeat("c7", 20)
	// insertReading assigns every validator voting power 10.
	insertReading(t, st, "vp1", created, msu, 2, probe.EndReadLabel, at, []endVal{
		{addr: live, rows: 2, w: ok},
		{addr: none, rows: 2, w: ok},
		{addr: zero, rows: 2, w: ok},
	})
	if _, err := st.UpsertValidatorIdentities([]scan.ValidatorIdentity{
		{ConsAddressHex: live, Moniker: "live", Tokens: "449996000000", Status: "BOND_STATUS_BONDED"},
		{ConsAddressHex: none, Moniker: "none", Status: "BOND_STATUS_BONDED"},
		{ConsAddressHex: zero, Moniker: "zero", Tokens: "0", Status: "BOND_STATUS_BONDED"},
	}, now); err != nil {
		t.Fatal(err)
	}
	ts := httptestServer(t, st)
	want := map[string]int64{live: 449_996, none: 10, zero: 0}

	// the list, in voting power order: the staking module's figure leads
	var list struct {
		Validators []struct {
			Address     string `json:"address"`
			VotingPower int64  `json:"voting_power"`
		} `json:"validators"`
	}
	if code := get(t, ts, "/v1/validators?window=all", &list); code != 200 {
		t.Fatalf("validators: %d", code)
	}
	var order []string
	for _, v := range list.Validators {
		order = append(order, v.Address)
		if w, mine := want[v.Address]; !mine || v.VotingPower != w {
			t.Errorf("list: %s has voting_power %d, want %d", v.Address, v.VotingPower, w)
		}
	}
	if strings.Join(order, " ") != strings.Join([]string{live, none, zero}, " ") {
		t.Errorf("list order %v, want %s, %s, %s", order, live, none, zero)
	}

	// the validator's own page says the same
	for addr, w := range want {
		var one struct {
			Validator struct {
				VotingPower int64 `json:"voting_power"`
			} `json:"validator"`
		}
		if code := get(t, ts, "/v1/validators/"+addr, &one); code != 200 {
			t.Fatalf("validator %s: %d", addr, code)
		}
		if one.Validator.VotingPower != w {
			t.Errorf("page: %s has voting_power %d, want %d", addr, one.Validator.VotingPower, w)
		}
	}

	// the blob keeps the power its split was computed from
	var blob struct {
		Assignments []struct {
			Validator   string `json:"validator_address"`
			VotingPower int64  `json:"voting_power"`
		} `json:"assignments"`
	}
	if code := get(t, ts, "/v1/blobs/vp1", &blob); code != 200 || len(blob.Assignments) != 3 {
		t.Fatalf("blob: %d, %+v", code, blob)
	}
	for _, a := range blob.Assignments {
		if a.VotingPower != 10 {
			t.Errorf("blob: %s assigned at voting_power %d, want the assignment's 10", a.Validator, a.VotingPower)
		}
	}
}
