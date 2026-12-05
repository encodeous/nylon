package core

import (
	"fmt"
	"log/slog"
	"net/netip"
	"strings"

	"github.com/encodeous/nylon/polyamide"
	"github.com/encodeous/nylon/state"
	"golang.zx2c4.com/wireguard/windows/tunnel/winipcfg"
)

func InitInterface(_ *slog.Logger, _ string) error {
	return nil
}

func ConfigureAlias(_ *slog.Logger, ifName string, addr netip.Addr) error {
	luid, err := windowsInterfaceLUID(ifName)
	if err != nil {
		return err
	}
	if err := luid.AddIPAddress(state.AddrToPrefix(addr)); err != nil {
		return fmt.Errorf("add address %s to %s: %w", addr, ifName, err)
	}
	return nil
}

func RemoveAlias(_ *slog.Logger, ifName string, addr netip.Addr) error {
	luid, err := windowsInterfaceLUID(ifName)
	if err != nil {
		return err
	}
	if err := luid.DeleteIPAddress(state.AddrToPrefix(addr)); err != nil {
		return fmt.Errorf("delete address %s from %s: %w", addr, ifName, err)
	}
	return nil
}

func ConfigureRoute(_ *slog.Logger, dev polyamide.TUNDevice, ifName string, prefix netip.Prefix) error {
	luid, nextHop, err := windowsRouteTarget(dev, ifName, prefix)
	if err != nil {
		return err
	}
	if err := luid.AddRoute(prefix, nextHop, 1); err != nil {
		return fmt.Errorf("add route %s via interface %s: %w", prefix, ifName, err)
	}
	return nil
}

func RemoveRoute(_ *slog.Logger, dev polyamide.TUNDevice, ifName string, prefix netip.Prefix) error {
	luid, nextHop, err := windowsRouteTarget(dev, ifName, prefix)
	if err != nil {
		return err
	}
	if err := luid.DeleteRoute(prefix, nextHop); err != nil {
		return fmt.Errorf("delete route %s via interface %s: %w", prefix, ifName, err)
	}
	return nil
}

func windowsInterfaceLUID(ifName string) (winipcfg.LUID, error) {
	interfaces, err := winipcfg.GetIfTable2Ex(winipcfg.MibIfEntryNormalWithoutStatistics)
	if err != nil {
		return 0, fmt.Errorf("find interface %s: %w", ifName, err)
	}
	for i := range interfaces {
		if strings.EqualFold(interfaces[i].Alias(), ifName) {
			return interfaces[i].InterfaceLUID, nil
		}
	}
	return 0, fmt.Errorf("interface %s not found", ifName)
}

func windowsRouteTarget(dev polyamide.TUNDevice, ifName string, prefix netip.Prefix) (winipcfg.LUID, netip.Addr, error) {
	native, ok := dev.(interface{ LUID() uint64 })
	if !ok {
		return 0, netip.Addr{}, fmt.Errorf("TUN interface %s does not expose a Windows LUID", ifName)
	}
	luid := winipcfg.LUID(native.LUID())
	if luid == 0 {
		return 0, netip.Addr{}, fmt.Errorf("TUN interface %s has no Windows LUID", ifName)
	}
	// An unspecified next hop of the matching family marks an on-link route.
	nextHop := netip.IPv6Unspecified()
	if prefix.Addr().Is4() {
		nextHop = netip.IPv4Unspecified()
	}
	return luid, nextHop, nil
}
