package scan

import (
	"bytes"
	"encoding/json"
	"testing"
)

// A publication records its settlement block's app version only from
// V12ClientAppVersion on: a record of a block below it is byte for byte what
// it was before the field existed, and reads back as below it.
func TestSettlementAppVersionIsWrittenFromV12(t *testing.T) {
	for v, want := range map[uint64]uint64{0: 0, FibreAppVersion: 0, 11: 0, V12ClientAppVersion: V12ClientAppVersion, 13: 13} {
		if got := settledUnder(v); got != want {
			t.Errorf("settledUnder(%d) = %d, want %d", v, got, want)
		}
	}
	below, err := json.Marshal(Publication{SettlementAppVersion: settledUnder(11)})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(below, []byte("settlement_app_version")) {
		t.Errorf("a record below app version 12 carries settlement_app_version: %s", below)
	}
	from, err := json.Marshal(Publication{SettlementAppVersion: settledUnder(12)})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(from, []byte(`"settlement_app_version":12`)) {
		t.Errorf("a record at app version 12 does not carry it: %s", from)
	}
}
