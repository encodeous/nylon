package core

import (
	"fmt"

	"github.com/encodeous/nylon/polyamide"
	"github.com/encodeous/nylon/protocol"
	"github.com/encodeous/nylon/state"
	"google.golang.org/protobuf/proto"
)

func (n *Nylon) transportHooks() polyamide.Hooks {
	return polyamide.Hooks{
		NewL2MHandler: func() polyamide.L2MHandler { return n.newMeshRouter() },
		Control:       func(m polyamide.ControlMessage) { n.handleNylonPacket(m.Payload, m.Endpoint, m.From) },
		EndpointLearned: func(peer polyamide.Peer, endpoint polyamide.Endpoint) {
			n.Dispatch(func() error {
				n.endpointLearned(state.NodeId(peer.ID()), endpoint, peer)
				return nil
			})
		},
	}
}

// routePacket drops packets that have no route.
func (n *Nylon) routePacket(packet polyamide.Packet) decision {
	tables := n.router.Tables.Load()
	if tables == nil {
		return decision{}
	}
	if entry, ok := tables.Exit.Lookup(packet.Destination()); ok && entry.Nh == n.LocalCfg.Id {
		if n.DBG_trace_tc {
			n.Trace.Submit(fmt.Sprintf("Exit: %v -> %v\n", packet.Source(), packet.Destination()))
		}
		return decision{action: actionM2T}
	}
	if packet.Incoming() {
		// The host routing table forwards incoming packets.
		if n.UseSystemRouting {
			return decision{action: actionM2T}
		}
		packet.DecrementTTL()
		if packet.TTL() == 0 {
			if n.DBG_trace_tc {
				n.Trace.Submit(fmt.Sprintf("TTL Expired: %v -> %v\n", packet.Source(), packet.Destination()))
			}
			return decision{action: actionM2T}
		}
	}
	if entry, ok := tables.Forward.Lookup(packet.Destination()); ok {
		if entry.Blackhole {
			return decision{}
		}
		if n.DBG_trace_tc {
			n.Trace.Submit(fmt.Sprintf("Fwd packet: %v -> %v, via %s\n", packet.Source(), packet.Destination(), entry.Nh))
		}
		// The transport sends to the peer's default endpoint, which SyncTransport keeps best first.
		if links := tables.Links[entry.Nh]; len(links) != 0 {
			return decision{action: actionM2L, to: links[0].Peer}
		}
		return decision{}
	}
	if n.DBG_trace_tc {
		n.Trace.Submit(fmt.Sprintf("Unhandled TC packet: %v -> %v\n", packet.Source(), packet.Destination()))
	}
	return decision{}
}
func (n *Nylon) SendNylon(pkt *protocol.Ny, endpoint polyamide.Endpoint, peer polyamide.Peer) error {
	return n.SendNylonBundle(&protocol.TransportBundle{Packets: []*protocol.Ny{pkt}}, endpoint, peer)
}
func (n *Nylon) SendNylonBundle(pkt *protocol.TransportBundle, endpoint polyamide.Endpoint, peer polyamide.Peer) error {
	data, err := (proto.MarshalOptions{Deterministic: true}).Marshal(pkt)
	if err != nil {
		return err
	}
	if peer == nil || peer.Transport() == nil {
		return polyamide.ErrInvalidHandle
	}
	return peer.Transport().SendControl(n.Context, peer, endpoint, data)
}

func (n *Nylon) handleNylonPacket(packet []byte, endpoint polyamide.Endpoint, peer polyamide.Peer) {
	defer func() {
		err := recover()
		if err != nil {
			n.Log.Error("panic while handling poly socket", "err", err)
		}
	}()

	bundle := &protocol.TransportBundle{}
	err := proto.Unmarshal(packet, bundle)
	if err != nil {
		n.Log.Debug("Failed to unmarshal packet", "err", err)
		return
	}

	nt := n.PeerMap.Load()
	if nt == nil {
		return // not loaded yet
	}
	if peer == nil {
		n.Log.Debug("dropping nylon packet without a peer")
		return
	}
	key, valid := peerPublicKey(peer)
	neigh, ok := (*nt)[key]
	ok = ok && valid
	if !ok {
		// Retired generations can still deliver callbacks during reconciliation.
		n.Log.Debug("dropping nylon packet from an unknown peer", "peer", peer.ID())
		return
	}

	for _, pkt := range bundle.Packets {
		switch pkt.Type.(type) {
		case *protocol.Ny_SeqnoRequestOp:
			n.Dispatch(func() error {
				return n.routerHandleSeqnoRequest(neigh, pkt.GetSeqnoRequestOp())
			})
		case *protocol.Ny_RouteOp:
			n.Dispatch(func() error {
				return n.routerHandleRouteUpdate(neigh, pkt.GetRouteOp())
			})
		case *protocol.Ny_AckRetractOp:
			n.Dispatch(func() error {
				return n.routerHandleAckRetract(neigh, pkt.GetAckRetractOp())
			})
		case *protocol.Ny_ProbeOp:
			// we don't want to wait for dispatch before responding to this packet
			handleProbe(n, pkt.GetProbeOp(), endpoint, peer, neigh)
		}
	}
}
