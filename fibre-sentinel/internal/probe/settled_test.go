package probe

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	cmtjson "github.com/cometbft/cometbft/libs/json"
	cmtversion "github.com/cometbft/cometbft/proto/tendermint/version"
	coretypes "github.com/cometbft/cometbft/rpc/core/types"
	cmttypes "github.com/cometbft/cometbft/types"

	"github.com/plsgiveup/fibre/fibre-sentinel/internal/scan"
)

// headerNode answers "header" with app version 11 below from and 12 from it
// on, and counts the reads per height.
type headerNode struct {
	srv   *httptest.Server
	mu    sync.Mutex
	reads map[int64]int
}

func newHeaderNode(t *testing.T, from int64) *headerNode {
	t.Helper()
	n := &headerNode{reads: map[int64]int{}}
	n.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params map[string]any  `json:"params"`
		}
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &req); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		if req.Method != "header" {
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32601,"message":"Method not found"}}`, req.ID)
			return
		}
		var height int64
		if h, ok := req.Params["height"].(string); ok {
			fmt.Sscan(h, &height)
		}
		n.mu.Lock()
		n.reads[height]++
		n.mu.Unlock()
		app := uint64(11)
		if height >= from {
			app = 12
		}
		raw, err := cmtjson.Marshal(coretypes.ResultHeader{Header: &cmttypes.Header{
			Version: cmtversion.Consensus{Block: 11, App: app}, ChainID: "chain-1", Height: height,
			Time: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}})
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, req.ID, raw)
	}))
	t.Cleanup(n.srv.Close)
	return n
}

func (n *headerNode) count(h int64) int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.reads[h]
}

// A publication written by a scanner older than settlement_app_version, but
// settled at app version 12, is read under the v12 client's rules: the
// version comes from its settlement block's header, read once per height.
// While the chain is below 12 nothing is read and nothing changes, and a
// record that carries the field is taken as it is.
func TestASettlementVersionTheRecordLacksComesFromTheBlockHeader(t *testing.T) {
	node := newHeaderNode(t, 100)
	c, err := scan.NewChain(node.srv.URL, 2*time.Second, scan.NewLogger(20))
	if err != nil {
		t.Fatal(err)
	}
	p := testProber(t)
	p.chain = c
	ctx := context.Background()
	pub := func(h int64) scan.Publication { return scan.Publication{SettlementHeight: h} }

	p.observer.AppVersion = 11
	if got := p.settled(ctx, pub(150)); got.SettlementAppVersion != 0 || node.count(150) != 0 {
		t.Fatalf("chain at 11: version %d, %d header reads; want 0 and none", got.SettlementAppVersion, node.count(150))
	}

	p.observer.AppVersion = 12
	for i := 0; i < 3; i++ {
		got := p.settled(ctx, pub(150))
		if got.SettlementAppVersion != 12 || !canonicalHost(got) || got.SettlementAppVersion < PlaintextAppVersion {
			t.Fatalf("settled at 12 without the field: version %d, want 12", got.SettlementAppVersion)
		}
	}
	if n := node.count(150); n != 1 {
		t.Fatalf("height 150 read %d times, want once", n)
	}

	if got := p.settled(ctx, pub(90)); got.SettlementAppVersion != 0 || canonicalHost(got) {
		t.Fatalf("settled at 11: version %d, want 0 (absent)", got.SettlementAppVersion)
	}
	// 90 is below 12, so every lower height is too: no read.
	if got := p.settled(ctx, pub(40)); got.SettlementAppVersion != 0 || node.count(40) != 0 {
		t.Fatalf("height 40 under a known v11 height: version %d, %d reads; want 0 and none", got.SettlementAppVersion, node.count(40))
	}

	if got := p.settled(ctx, scan.Publication{SettlementHeight: 160, SettlementAppVersion: 13}); got.SettlementAppVersion != 13 || node.count(160) != 0 {
		t.Fatalf("a record with the field: version %d, %d reads; want 13 and none", got.SettlementAppVersion, node.count(160))
	}
}
