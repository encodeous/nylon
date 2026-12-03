package polyamide

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

// batchTransport records submitted packets and counts its submitters.
type batchTransport struct {
	Transport
	batches    [][]M2LPacket
	submitters int
	err        error
}

func (t *batchTransport) NewM2LSubmitter() M2LSubmitter { t.submitters++; return t }

func (t *batchTransport) Submit(_ context.Context, packets []M2LPacket) error {
	batch := make([]M2LPacket, len(packets))
	for i, p := range packets {
		batch[i] = p
		batch[i].Buffer = CopyBuffer(p.Buffer.Packet())
		p.Buffer.Release()
	}
	t.batches = append(t.batches, batch)
	return t.err
}

type batchPeer struct {
	owner Transport
	id    string
}

func (p *batchPeer) Transport() Transport { return p.owner }
func (p *batchPeer) ID() string           { return p.id }
func (*batchPeer) PublicKey() PublicKey   { return PublicKey{} }

func TestM2LBatchGroupsByTransport(t *testing.T) {
	a, b := new(batchTransport), new(batchTransport)
	pa1, pa2, pb := &batchPeer{a, "a1"}, &batchPeer{a, "a2"}, &batchPeer{b, "b"}
	var batch M2LBatch
	for i := range 2 {
		require.NoError(t, batch.Add(M2LPacket{Buffer: CopyBuffer([]byte{0}), To: pa1}))
		require.NoError(t, batch.Add(M2LPacket{Buffer: CopyBuffer([]byte{1}), To: pb}))
		require.NoError(t, batch.Add(M2LPacket{Buffer: CopyBuffer([]byte{2}), To: pa2}))
		require.NoError(t, batch.Submit(context.Background()))
		require.Len(t, a.batches, i+1)
		require.Len(t, b.batches, i+1)
	}
	require.Len(t, a.batches[0], 2)
	require.Same(t, pa1, a.batches[0][0].To)
	require.Same(t, pa2, a.batches[0][1].To)
	require.Equal(t, []byte{2}, a.batches[0][1].Buffer.Packet())
	require.Same(t, pb, b.batches[0][0].To)
	// Submit empties the batch, and the batch keeps one submitter per transport.
	require.NoError(t, batch.Submit(context.Background()))
	require.Len(t, a.batches, 2)
	require.Equal(t, 1, a.submitters)
	require.Equal(t, 1, b.submitters)
}

func TestM2LBatchErrorsDoNotStopOtherTransports(t *testing.T) {
	failed := errors.New("submit failed")
	a, b := &batchTransport{err: failed}, new(batchTransport)
	var batch M2LBatch
	require.ErrorIs(t, batch.Add(M2LPacket{Buffer: CopyBuffer([]byte{0}), To: &batchPeer{id: "retired"}}), ErrInvalidHandle)
	require.ErrorIs(t, batch.Add(M2LPacket{Buffer: CopyBuffer([]byte{0})}), ErrInvalidHandle)
	require.NoError(t, batch.Add(M2LPacket{Buffer: CopyBuffer([]byte{1}), To: &batchPeer{a, "a"}}))
	require.NoError(t, batch.Add(M2LPacket{Buffer: CopyBuffer([]byte{2}), To: &batchPeer{b, "b"}}))
	require.ErrorIs(t, batch.Submit(context.Background()), failed)
	require.Len(t, a.batches, 1)
	require.Len(t, b.batches, 1)
}
