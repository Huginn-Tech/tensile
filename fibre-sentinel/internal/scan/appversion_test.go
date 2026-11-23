package scan

import (
	"encoding/json"
	"strings"
	"testing"
)

// A publication records the app version of its settlement block only from
// PlaintextAppVersion on: below it the field is not written, so the record
// is what it was before the field existed.
func TestSettlementAppVersionIsWrittenOnlyFromThePlaintextVersion(t *testing.T) {
	const key = `"settlement_app_version"`
	for _, v := range []uint64{0, FibreAppVersion, PlaintextAppVersion - 1} {
		if got := settledUnder(v); got != 0 {
			t.Errorf("a block at app v%d records %d, want nothing", v, got)
		}
		raw, err := json.Marshal(Publication{SchemaVersion: SchemaVersion, PromiseHash: "aa", SettlementAppVersion: settledUnder(v)})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), key) {
			t.Errorf("a publication settled at app v%d carries %s: %s", v, key, raw)
		}
	}
	for _, v := range []uint64{PlaintextAppVersion, PlaintextAppVersion + 1} {
		if got := settledUnder(v); got != v {
			t.Errorf("a block at app v%d records %d, want %d", v, got, v)
		}
		raw, err := json.Marshal(Publication{SchemaVersion: SchemaVersion, PromiseHash: "aa", SettlementAppVersion: settledUnder(v)})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(raw), key) {
			t.Fatalf("a publication settled at app v%d does not carry %s: %s", v, key, raw)
		}
		var back Publication
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Fatal(err)
		}
		if back.SettlementAppVersion != v {
			t.Errorf("read back app v%d, want %d", back.SettlementAppVersion, v)
		}
	}
}

// A record without the field, which is every record written before it
// existed, reads as below PlaintextAppVersion.
func TestAPublicationWithoutTheFieldReadsAsBelowThePlaintextVersion(t *testing.T) {
	var p Publication
	if err := json.Unmarshal([]byte(`{"schema_version":2,"promise_hash":"aa","settlement_height":100}`), &p); err != nil {
		t.Fatal(err)
	}
	if p.SettlementAppVersion >= PlaintextAppVersion {
		t.Fatalf("a record without the field reads as app v%d", p.SettlementAppVersion)
	}
}

// The number is a constant of the record.
func TestPlaintextAppVersionIsTwelve(t *testing.T) {
	if PlaintextAppVersion != 12 {
		t.Fatalf("PlaintextAppVersion = %d: it is a constant of the record and does not move", PlaintextAppVersion)
	}
}
