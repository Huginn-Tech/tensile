package probe

import (
	"sync"
	"sync/atomic"

	"github.com/celestiaorg/celestia-app/v12/pkg/rsema1d"
	"github.com/celestiaorg/celestia-app/v12/pkg/rsema1d/rlc"
)

// rowCheck is the ShardVerifier one blob's reading shares: the blob's
// Reconstructor, with the check of every original row's RLC against the
// commitment done on each answer, as it was done before celestia-app v12.
//
// From v12, Reconstructor.Add checks every row's Merkle proof and the parity
// rows' RLCs, but the original rows' RLCs only in the first batch it accepts;
// the rest wait for Reconstructor.Reconstruct, once the blob's rows are
// enough. A validator's answer is judged on its own, so it would be marked
// verified (CommitmentVerified) with an original row whose committed bytes do
// not match the committed RLC value, and the next validator's answer, not
// this one, would carry the fault. rowCheck runs that check per answer with
// the module's own Verifier, as v11's Reconstructor.Add did: the first answer
// that verifies in full fixes the RLC, and each later answer has its original
// rows checked against it (Verifier.VerifyShared) before Add counts them. An
// answer that fails is counted as nothing, as before.
type rowCheck struct {
	*rsema1d.Reconstructor

	commitment rsema1d.Commitment
	k          int
	v          *rsema1d.Verifier

	mu    sync.Mutex
	ready atomic.Bool
	// rlc is the RLC vector of the first answer that verified in full; Add
	// hands it to the Reconstructor from then on, so an answer whose own RLC
	// vector is wrong is judged by its rows, as before.
	rlc rlc.Vector
}

// newRowCheck builds the row check for one blob's reading.
func (c *Coder) newRowCheck(commitment [32]byte) (*rowCheck, error) {
	rec, err := c.c.NewReconstructor(rsema1d.Commitment(commitment))
	if err != nil {
		return nil, err
	}
	v, err := rsema1d.NewVerifier(c.cfg)
	if err != nil {
		return nil, err
	}
	return &rowCheck{Reconstructor: rec, commitment: rsema1d.Commitment(commitment), k: c.originalRows, v: v}, nil
}

// Add checks an answer's rows against the commitment, original rows' RLCs
// included, then keeps the ones the reading had not seen
// (Reconstructor.Add). Safe for concurrent use.
func (r *rowCheck) Add(proofs []*rsema1d.RowProof, rlcv rlc.Vector) ([]*rsema1d.RowProof, error) {
	use, err := r.check(proofs, rlcv)
	if err != nil {
		return nil, err
	}
	return r.Reconstructor.Add(proofs, use)
}

// check returns the RLC vector Add gives the Reconstructor, or the reason
// the answer does not verify. Until one answer has verified in full, an
// answer is verified in full with its own RLC vector (Verifier.Verify, one
// at a time); after that, only its original rows, against the RLC that
// verified (Verifier.VerifyShared, concurrently). Both calls check the
// Merkle proofs of the rows they are given, and Reconstructor.Add checks
// every row's again with a Verifier of its own, so the rows checked here
// are proven twice. The parity rows of an answer after the first are left
// to Reconstructor.Add alone.
func (r *rowCheck) check(proofs []*rsema1d.RowProof, rlcv rlc.Vector) (rlc.Vector, error) {
	if r.ready.Load() {
		return r.rlc, r.originals(proofs)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ready.Load() {
		return r.rlc, r.originals(proofs)
	}
	if err := r.v.Verify(r.commitment, proofs, rlcv); err != nil {
		return nil, err
	}
	r.rlc = append(rlc.Vector(nil), rlcv...)
	r.ready.Store(true)
	return r.rlc, nil
}

// originals checks the original rows of an answer against the cached RLC.
func (r *rowCheck) originals(proofs []*rsema1d.RowProof) error {
	var orig []*rsema1d.RowProof
	for _, p := range proofs {
		if p != nil && p.Index >= 0 && p.Index < r.k {
			orig = append(orig, p)
		}
	}
	if len(orig) == 0 {
		return nil
	}
	return r.v.VerifyShared(r.commitment, orig)
}
