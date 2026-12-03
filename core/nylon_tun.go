package core

import (
	"errors"
	"fmt"

	"github.com/encodeous/nylon/polyamide"
	"github.com/encodeous/polyamide-wireguard-go/tun"
)

func (n *Nylon) startTUNReader() {
	n.tunWorkers.Add(1)
	go func() {
		defer n.tunWorkers.Done()
		reader, err := polyamide.NewT2MReader(n.Tun)
		if err != nil {
			n.Cancel(err)
			return
		}
		n.t2mReader.Store(reader)
		// An MTU change before Store is not lost: read the MTU again after it.
		if mtu, err := n.Tun.MTU(); err == nil && mtu > 0 {
			reader.SetMTU(mtu)
		}
		router := n.newMeshRouter()
		for n.Context.Err() == nil {
			packets, readErr := reader.Read()
			if len(packets) != 0 {
				if err := router.route(packets); err != nil && n.Context.Err() == nil {
					n.Log.Warn("failed to route T2M packets", "err", err)
				}
			}
			if readErr != nil {
				// Like upstream WireGuard, a read with too many segments only drops packets.
				if errors.Is(readErr, tun.ErrTooManySegments) {
					n.Log.Debug("dropped packets from multi-segment TUN read", "err", readErr)
					continue
				}
				if n.Context.Err() == nil {
					n.Cancel(fmt.Errorf("read TUN packets: %w", readErr))
				}
				return
			}
		}
	}()
}

// watchTUNEvents passes TUN MTU changes to the transports and logs up and down
// events. Transports keep running while the TUN interface is down.
func (n *Nylon) watchTUNEvents() {
	tunDev, ok := n.Tun.(interface{ Events() <-chan tun.Event })
	if !ok {
		return
	}
	n.tunWorkers.Add(1)
	go func() {
		defer n.tunWorkers.Done()
		for event := range tunDev.Events() {
			if event&tun.EventMTUUpdate != 0 {
				n.applyTUNMTU()
			}
			if event&tun.EventUp != 0 {
				n.Log.Info("TUN interface is up", "name", n.Interface)
			}
			if event&tun.EventDown != 0 {
				n.Log.Warn("TUN interface is down", "name", n.Interface)
			}
		}
	}()
}

func (n *Nylon) applyTUNMTU() {
	mtu, err := n.Tun.MTU()
	if err != nil || mtu <= 0 {
		n.Log.Error("failed to read TUN MTU", "mtu", mtu, "err", err)
		return
	}
	for _, transport := range n.Transports {
		transport.SetTUNMTU(mtu)
	}
	if reader := n.t2mReader.Load(); reader != nil {
		reader.SetMTU(mtu)
	}
}
