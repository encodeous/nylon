package core

import (
	"errors"

	"github.com/encodeous/nylon/polyamide"
)

// Packet paths are named by the hops they cross between L (a link to a
// neighbour), M (this node's mesh routing) and T (this node's TUN). See polyamide/README.md.

// action is what the mesh does with a packet. The zero action drops it.
type action uint8

const (
	actionDrop action = iota
	actionM2T
	actionM2L
)

type decision struct {
	action action
	to     polyamide.Peer // next hop for actionM2L
}

// meshRouter routes packets for one goroutine: the TUN reader (T2M), or a
// transport goroutine as its polyamide.L2MHandler (L2M). It is never used
// concurrently, so its batches keep their storage between calls.
type meshRouter struct {
	n   *Nylon
	m2l polyamide.M2LBatch
	m2t polyamide.M2TBatch
}

func (n *Nylon) newMeshRouter() *meshRouter { return &meshRouter{n: n} }

// Handle routes L2M packets.
func (r *meshRouter) Handle(packets []polyamide.Packet) {
	if err := r.route(packets); err != nil && r.n.Context.Err() == nil && r.n.Log != nil {
		r.n.Log.Warn("failed to route L2M packets", "err", err)
	}
}

// route sends each packet M2L to its next hop, or M2T when it is for this node,
// and releases dropped packets. It owns every packet's Buffer.
func (r *meshRouter) route(packets []polyamide.Packet) error {
	var err error
	for _, packet := range packets {
		d := r.n.routePacket(packet)
		switch d.action {
		case actionM2T:
			r.m2t.Add(packet.Buffer)
		case actionM2L:
			err = errors.Join(err, r.m2l.Add(polyamide.M2LPacket{Buffer: packet.Buffer, To: d.to}))
		default:
			packet.Buffer.Release()
		}
	}
	err = errors.Join(err, r.m2l.Submit(r.n.Context))
	return errors.Join(err, r.m2t.Write(r.n.Tun))
}
