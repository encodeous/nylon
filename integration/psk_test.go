//go:build integration

package integration

import (
	"net/netip"
	"testing"
	"time"

	"github.com/encodeous/nylon/state"
	"github.com/stretchr/testify/assert"
	"go.uber.org/goleak"
)

func TestPresharedKeyMismatchBlocksLinkUntilApplied(t *testing.T) {
	defer goleak.VerifyNone(t)

	vh := &VirtualHarness{UntrackedRouting: true}
	a1 := "192.168.50.1:1234"
	vh.NewNode("a", "10.0.0.1/32")
	b1 := "192.168.50.2:1234"
	vh.NewNode("b", "10.0.0.2/32")
	vh.Central.Graph = []string{"a, b"}
	first := state.GeneratePresharedKey()
	vh.Central.PresharedKey = &first
	vh.Endpoints = map[string]state.NodeId{
		a1: "a",
		b1: "b",
	}
	vh.AddLink(a1, b1)
	vh.AddLink(b1, a1)

	errs := vh.Start()
	defer vh.Stop()

	received := make(chan byte, 16)
	vh.Net.SelfHandler = func(node state.NodeId, _, dst netip.Addr, data []byte) bool {
		if node == "a" && dst == netip.MustParseAddr("10.0.0.1") && len(data) != 0 {
			select {
			case received <- data[0]:
			default:
			}
		}
		return true
	}
	sendFromB := func(payload byte) {
		vh.Net.Send("b", "10.0.0.2", "10.0.0.1", []byte{payload}, 64)
	}
	waitFromB := func(payload byte) {
		t.Helper()
		timeout := time.NewTimer(10 * time.Second)
		defer timeout.Stop()
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case got := <-received:
				if got == payload {
					return
				}
			case <-ticker.C:
				sendFromB(payload)
			case err := <-errs:
				t.Fatal(err)
			case <-timeout.C:
				t.Fatalf("timed out waiting for payload %d", payload)
			}
		}
	}

	waitFromB(1)

	err, next := vh.Central.Clone()
	assert.NoError(t, err)
	next.Timestamp++
	second := state.GeneratePresharedKey()
	next.PresharedKey = &second

	// b drops its session and handshakes with a key a does not have yet.
	b := vh.Nylons[vh.IndexOf("b")].Load()
	applyConfigAndWait(t, b, next)
	deadline := time.After(3 * time.Second)
	ticker := time.NewTicker(100 * time.Millisecond)
mismatched:
	for {
		select {
		case got := <-received:
			if got == 2 {
				t.Fatalf("payload %d crossed a link with mismatched preshared keys", got)
			}
		case <-ticker.C:
			sendFromB(2)
		case err := <-errs:
			t.Fatal(err)
		case <-deadline:
			break mismatched
		}
	}
	ticker.Stop()

	// Applying the new key on a restores the link.
	a := vh.Nylons[vh.IndexOf("a")].Load()
	applyConfigAndWait(t, a, next)
	waitFromB(3)
}
