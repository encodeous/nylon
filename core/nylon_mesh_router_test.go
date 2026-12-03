package core

import (
	"context"
	"errors"
	"net/netip"
	"testing"

	"github.com/encodeous/nylon/polyamide"
	"github.com/encodeous/nylon/state"
	"github.com/encodeous/polyamide-wireguard-go/tun/tuntest"
	"github.com/gaissmai/bart"
	"github.com/stretchr/testify/require"
)

// failingTransport counts M2LSubmitters and fails every submit.
type failingTransport struct {
	polyamide.Transport
	err        error
	submitters int
	sent       int
}

func (t *failingTransport) NewM2LSubmitter() polyamide.M2LSubmitter { t.submitters++; return t }

func (t *failingTransport) Submit(_ context.Context, packets []polyamide.M2LPacket) error {
	for _, packet := range packets {
		packet.Buffer.Release()
	}
	t.sent++
	return t.err
}

func TestMeshRouterErrorsDoNotStopOtherTransports(t *testing.T) {
	failed := errors.New("send failed")
	a := &failingTransport{err: failed}
	b := &tunTransport{packets: make(chan []byte, 2)}
	n := &Nylon{Context: context.Background()}
	forward := new(bart.Table[RouteTableEntry])
	forward.Insert(netip.MustParsePrefix("10.0.0.1/32"), RouteTableEntry{Nh: "a"})
	forward.Insert(netip.MustParsePrefix("10.0.0.2/32"), RouteTableEntry{Nh: "b"})
	forward.Insert(netip.MustParsePrefix("10.0.0.3/32"), RouteTableEntry{Nh: "retired"})
	n.router.Tables.Store(&ForwardingTables{Forward: forward, Exit: new(bart.Table[RouteTableEntry]), Links: map[state.NodeId][]Link{
		"a":       {{Peer: &routingPeer{transport: a, id: "a"}}},
		"b":       {{Peer: &routingPeer{transport: b, id: "b"}}},
		"retired": {{Peer: &routingPeer{id: "retired"}}}, // no transport
	}})
	packet := func(dest string) []byte {
		return tuntest.Ping(netip.MustParseAddr(dest), netip.MustParseAddr("10.1.0.1"))
	}
	r := n.newMeshRouter()
	for range 2 {
		err := r.route(t2mPackets(packet("10.0.0.1"), packet("10.0.0.2"), packet("10.0.0.3")))
		require.ErrorIs(t, err, failed)
		require.ErrorIs(t, err, polyamide.ErrInvalidHandle)
		require.Equal(t, packet("10.0.0.2"), <-b.packets)
	}
	require.Equal(t, 2, a.sent)
	// A mesh router keeps one M2LSubmitter per transport.
	require.Equal(t, 1, a.submitters)
}
