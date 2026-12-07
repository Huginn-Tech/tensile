package probe

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"strings"
	"testing"

	"github.com/celestiaorg/celestia-app/v12/pkg/rsema1d"
	"github.com/celestiaorg/celestia-app/v12/pkg/rsema1d/field"
	"github.com/celestiaorg/celestia-app/v12/pkg/rsema1d/merkle"
	"github.com/celestiaorg/celestia-app/v12/pkg/rsema1d/rlc"
)

// poisonedBlob commits, at original row bad, other bytes than the row the
// committed RLC vector was computed from, as celestia-app v12's own test
// does (pkg/rsema1d/reconstructor_deferred_test.go, poisonedEncode): that
// row's Merkle proof verifies and its RLC does not. Every other row verifies.
func poisonedBlob(t *testing.T, coder *Coder, bad int) (*merkle.Tree, [][]byte, rlc.Vector, [32]byte) {
	t.Helper()
	const size = 256
	k, n := coder.originalRows, coder.totalRows-coder.originalRows
	rows := make([][]byte, k+n)
	for i := range rows {
		rows[i] = make([]byte, size)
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
	honest := make([][]byte, k+n)
	for i := range honest {
		honest[i] = bytes.Clone(ed.Row(i))
	}
	committed := append([][]byte(nil), honest...)
	committed[bad] = bytes.Repeat([]byte{0xab}, size)

	tree := merkle.NewTree(nil, committed, 1)
	rowRoot := tree.Root()
	vec := rlc.Compute(honest[:k], rlc.DeriveCoefficients(rowRoot, k, n, size, 1), 1)
	buf := make([]byte, k*field.GF128Size)
	rlc.Encode(buf, vec)
	leaves := make([][]byte, k)
	for i := range leaves {
		leaves[i] = buf[i*field.GF128Size : (i+1)*field.GF128Size]
	}
	rlcRoot := merkle.NewTree(nil, leaves, 1).Root()
	return tree, committed, vec, sha256.Sum256(append(rowRoot[:], rlcRoot[:]...))
}

// proofsOf is one answer: the rows at indices with their proofs.
func proofsOf(t *testing.T, tree *merkle.Tree, rows [][]byte, indices ...int) []*rsema1d.RowProof {
	t.Helper()
	out := make([]*rsema1d.RowProof, len(indices))
	for i, idx := range indices {
		path, err := tree.Proof(idx)
		if err != nil {
			t.Fatal(err)
		}
		out[i] = &rsema1d.RowProof{Index: idx, Row: bytes.Clone(rows[idx]), RowProof: path}
	}
	return out
}

// From celestia-app v12, Reconstructor.Add leaves the RLC check of an
// answer's original rows to Reconstruct, except in the first answer it
// accepts. A reading judges each validator's answer on its own, so rowCheck
// runs that check on every answer, as Add did through v11: the answer that
// carries a Merkle-valid row whose RLC does not match is refused, nothing of
// it is counted, and the answers around it verify as before.
func TestRowCheckChecksEveryAnswersOriginalRows(t *testing.T) {
	coder, err := NewCoder(16, 64)
	if err != nil {
		t.Fatal(err)
	}
	const bad = 5
	tree, rows, vec, commitment := poisonedBlob(t, coder, bad)

	// The module's Add alone takes the bad row in a later answer. When it
	// stops doing so, rowCheck's own check is no longer needed.
	rec, err := coder.c.NewReconstructor(commitment)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rec.Add(proofsOf(t, tree, rows, 0, 1, 20), vec); err != nil {
		t.Fatalf("Reconstructor.Add, first answer: %v", err)
	}
	if _, err := rec.Add(proofsOf(t, tree, rows, bad, 21), vec); err != nil {
		t.Fatalf("Reconstructor.Add now refuses a later answer's bad original row (%v): see whether rowCheck is still needed", err)
	}

	rc, err := coder.newRowCheck(commitment)
	if err != nil {
		t.Fatal(err)
	}
	if novel, err := rc.Add(proofsOf(t, tree, rows, 0, 1, 20), vec); err != nil || len(novel) != 3 {
		t.Fatalf("first answer: %d novel, %v", len(novel), err)
	}
	have := rc.Have()
	if _, err := rc.Add(proofsOf(t, tree, rows, bad, 21), vec); err == nil || !strings.Contains(err.Error(), "computed RLC does not match") {
		t.Fatalf("the answer with the bad original row: %v, want the RLC mismatch", err)
	}
	if rc.Have() != have {
		t.Fatalf("a refused answer was counted: have %d, was %d", rc.Have(), have)
	}
	// an honest answer after it verifies, even with a wrong RLC vector of
	// its own: the RLC that verified first is the one it is checked against
	wrong := make(rlc.Vector, len(vec))
	if novel, err := rc.Add(proofsOf(t, tree, rows, 2, 3, 30), wrong); err != nil || len(novel) != 3 {
		t.Fatalf("honest answer after the bad one: %d novel, %v", len(novel), err)
	}
	if rc.Have() != have+3 {
		t.Fatalf("have %d, want %d", rc.Have(), have+3)
	}

	// The bad row in the first answer is refused too, and the next answer
	// is then checked in full with its own RLC vector.
	first, err := coder.newRowCheck(commitment)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := first.Add(proofsOf(t, tree, rows, bad, 0), vec); err == nil {
		t.Fatal("a first answer with the bad original row verified")
	}
	if novel, err := first.Add(proofsOf(t, tree, rows, 0, 1), vec); err != nil || len(novel) != 2 {
		t.Fatalf("answer after a refused first one: %d novel, %v", len(novel), err)
	}
}
