//go:build integration

package integration

import (
	"net/netip"
	"testing"
	"testing/synctest"
	"time"

	"github.com/encodeous/nylon/state"
	"github.com/stretchr/testify/require"
)

func TestPresharedKeyMismatchBlocksLinkUntilApplied(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := NewHarness(t)
		h.UntrackedRouting = true
		a1, b1 := "192.168.50.1:1234", "192.168.50.2:1234"
		h.AddNode("a", "10.0.0.1/32", a1)
		h.AddNode("b", "10.0.0.2/32", b1)
		h.Central.Graph = []string{"a, b"}
		first := state.GeneratePresharedKey()
		h.Central.PresharedKey = &first
		h.Connect(a1, b1)

		received := make(chan byte, 16)
		bAddr := netip.MustParseAddr("10.0.0.2")
		h.OnDeliver(func(node state.NodeId, _, dst netip.Addr, data []byte) bool {
			if node == "b" && dst == bAddr && len(data) != 0 {
				select {
				case received <- data[0]:
				default:
				}
			}
			return true
		})
		h.Start()
		waitForPayload(h, received, 1)

		err, next := h.Central.Clone()
		require.NoError(t, err)
		next.Timestamp++
		second := state.GeneratePresharedKey()
		next.PresharedKey = &second

		// b comes back with a key a does not have, so no handshake between them completes.
		h.RestartNode("b", *next, nil)
		stop := h.SendEvery(100*time.Millisecond, "a", "10.0.0.1", "10.0.0.2", []byte{2}, 64)
		select {
		case got := <-received:
			t.Fatalf("payload %d crossed a link with mismatched preshared keys", got)
		case <-time.After(30 * time.Second):
		}
		stop()

		// Applying the new key on the live node restores the link.
		h.ApplyConfig("a", next)
		waitForPayload(h, received, 3)
	})
}
