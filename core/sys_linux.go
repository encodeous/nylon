package core

import (
	"fmt"
	"log/slog"
	"net/netip"

	"github.com/encodeous/nylon/polyamide"
	"github.com/encodeous/nylon/state"
	"github.com/vishvananda/netlink"
	"go4.org/netipx"
)

func InitInterface(_ *slog.Logger, ifName string) error {
	link, err := linuxLink(ifName)
	if err != nil {
		return err
	}
	if err := netlink.LinkSetUp(link); err != nil {
		return fmt.Errorf("bring up interface %s: %w", ifName, err)
	}
	return nil
}

func ConfigureAlias(_ *slog.Logger, ifName string, addr netip.Addr) error {
	link, err := linuxLink(ifName)
	if err != nil {
		return err
	}
	address := netlink.Addr{IPNet: netipx.PrefixIPNet(state.AddrToPrefix(addr))}
	if addr.Is4() && addr.IsLoopback() {
		address.Scope = int(netlink.SCOPE_HOST)
	}
	if err := netlink.AddrAdd(link, &address); err != nil {
		return fmt.Errorf("add address %s to %s: %w", addr, ifName, err)
	}
	return nil
}

func RemoveAlias(_ *slog.Logger, ifName string, addr netip.Addr) error {
	link, err := linuxLink(ifName)
	if err != nil {
		return err
	}
	address := netlink.Addr{IPNet: netipx.PrefixIPNet(state.AddrToPrefix(addr))}
	if err := netlink.AddrDel(link, &address); err != nil {
		return fmt.Errorf("delete address %s from %s: %w", addr, ifName, err)
	}
	return nil
}

func ConfigureRoute(_ *slog.Logger, _ polyamide.TUNDevice, ifName string, prefix netip.Prefix) error {
	route, err := linuxRoute(ifName, prefix)
	if err != nil {
		return err
	}
	// Match the scope of a direct route added by iproute2.
	if prefix.Addr().Is4() {
		route.Scope = netlink.SCOPE_LINK
	}
	if err := netlink.RouteAdd(&route); err != nil {
		return fmt.Errorf("add route %s via interface %s: %w", prefix, ifName, err)
	}
	return nil
}

func RemoveRoute(_ *slog.Logger, _ polyamide.TUNDevice, ifName string, prefix netip.Prefix) error {
	route, err := linuxRoute(ifName, prefix)
	if err != nil {
		return err
	}
	if prefix.Addr().Is4() {
		// An unspecified scope lets IPv4 deletion match by prefix and interface.
		route.Scope = netlink.SCOPE_NOWHERE
	}
	if err := netlink.RouteDel(&route); err != nil {
		return fmt.Errorf("delete route %s via interface %s: %w", prefix, ifName, err)
	}
	return nil
}

func linuxLink(ifName string) (netlink.Link, error) {
	link, err := netlink.LinkByName(ifName)
	if err != nil {
		return nil, fmt.Errorf("find interface %s: %w", ifName, err)
	}
	return link, nil
}

func linuxRoute(ifName string, prefix netip.Prefix) (netlink.Route, error) {
	link, err := linuxLink(ifName)
	if err != nil {
		return netlink.Route{}, err
	}
	if !prefix.IsValid() {
		return netlink.Route{}, fmt.Errorf("invalid route prefix %s", prefix)
	}
	return netlink.Route{LinkIndex: link.Attrs().Index, Dst: netipx.PrefixIPNet(prefix)}, nil
}
