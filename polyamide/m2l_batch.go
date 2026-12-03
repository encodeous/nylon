package polyamide

import (
	"context"
	"errors"
)

// M2LBatch collects M2L packets for one goroutine, grouped by transport, and
// persists its storage across calls
type M2LBatch struct {
	queues []m2lQueue
}

type m2lQueue struct {
	transport Transport
	submitter M2LSubmitter
	packets   []M2LPacket
}

// Add queues a packet for its peer's transport and owns its Buffer. A packet
// that cannot be queued is released.
func (b *M2LBatch) Add(packet M2LPacket) error {
	if packet.To == nil || packet.To.Transport() == nil {
		packet.Buffer.Release()
		return ErrInvalidHandle
	}
	q := b.queueFor(packet.To.Transport())
	q.packets = append(q.packets, packet)
	return nil
}

// Submit submits the queued packets
func (b *M2LBatch) Submit(ctx context.Context) error {
	var err error
	for i := range b.queues {
		q := &b.queues[i]
		if len(q.packets) == 0 {
			continue
		}
		err = errors.Join(err, q.submitter.Submit(ctx, q.packets))
		clear(q.packets)
		q.packets = q.packets[:0]
	}
	return err
}

// queueFor returns the queue for transport, creating its M2LSubmitter on first use.
func (b *M2LBatch) queueFor(transport Transport) *m2lQueue {
	// loop is faster than map for few transports
	for i := range b.queues {
		if b.queues[i].transport == transport {
			return &b.queues[i]
		}
	}
	b.queues = append(b.queues, m2lQueue{transport: transport, submitter: transport.NewM2LSubmitter()})
	return &b.queues[len(b.queues)-1]
}
