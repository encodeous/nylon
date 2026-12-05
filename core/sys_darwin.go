package core

import (
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"strconv"
	"unsafe"

	"github.com/encodeous/nylon/polyamide"
	"golang.org/x/net/route"
	"golang.org/x/sys/unix"
)

// The IPv6 requests come from Darwin's <netinet6/in6_var.h>.
const (
	darwinAddIPv6Address    = 0x8080691a // SIOCAIFADDR_IN6
	darwinDeleteIPv6Address = 0x81206919 // SIOCDIFADDR_IN6
	darwinInfiniteLifetime  = ^uint32(0)
)

type darwinIfReq4 struct {
	Name    [unix.IFNAMSIZ]byte
	Address unix.RawSockaddrInet4
}

type darwinAliasReq4 struct {
	darwinIfReq4
	Destination unix.RawSockaddrInet4
	Mask        unix.RawSockaddrInet4
}

type darwinIfReq6 struct {
	Name    [unix.IFNAMSIZ]byte
	Address unix.RawSockaddrInet6
	// The in6_ifreq union is sized for the ICMPv6 statistics (34 uint64s).
	_ [34*8 - unix.SizeofSockaddrInet6]byte
}

type darwinAliasReq6 struct {
	Name              [unix.IFNAMSIZ]byte
	Address           unix.RawSockaddrInet6
	Destination       unix.RawSockaddrInet6
	Mask              unix.RawSockaddrInet6
	Flags             int32
	ExpiresAt         int64
	PreferredUntil    int64
	ValidLifetime     uint32
	PreferredLifetime uint32
}

// Darwin ioctl request numbers encode the size of the argument buffer.
var (
	_ [unix.SIOCDIFADDR >> 16 & 0x1fff]byte        = [unsafe.Sizeof(darwinIfReq4{})]byte{}
	_ [unix.SIOCAIFADDR >> 16 & 0x1fff]byte        = [unsafe.Sizeof(darwinAliasReq4{})]byte{}
	_ [darwinDeleteIPv6Address >> 16 & 0x1fff]byte = [unsafe.Sizeof(darwinIfReq6{})]byte{}
	_ [darwinAddIPv6Address >> 16 & 0x1fff]byte    = [unsafe.Sizeof(darwinAliasReq6{})]byte{}
)

func InitInterface(_ *slog.Logger, _ string) error {
	return nil
}

func ConfigureAlias(_ *slog.Logger, ifName string, addr netip.Addr) error {
	if err := updateDarwinAlias(ifName, addr, true); err != nil {
		return fmt.Errorf("add address %s to %s: %w", addr, ifName, err)
	}
	return nil
}

func RemoveAlias(_ *slog.Logger, ifName string, addr netip.Addr) error {
	if err := updateDarwinAlias(ifName, addr, false); err != nil {
		return fmt.Errorf("delete address %s from %s: %w", addr, ifName, err)
	}
	return nil
}

func updateDarwinAlias(ifName string, addr netip.Addr, add bool) error {
	if !addr.IsValid() {
		return fmt.Errorf("invalid IP address")
	}
	var name [unix.IFNAMSIZ]byte
	cName, err := unix.ByteSliceFromString(ifName)
	if err != nil || len(cName) > len(name) {
		return fmt.Errorf("invalid interface name %q", ifName)
	}
	copy(name[:], cName)

	if addr.Is4() {
		request := darwinIfReq4{
			Name:    name,
			Address: unix.RawSockaddrInet4{Len: unix.SizeofSockaddrInet4, Family: unix.AF_INET, Addr: addr.As4()},
		}
		if !add {
			return darwinAddressIoctl(unix.AF_INET, unix.SIOCDIFADDR, unsafe.Pointer(&request))
		}
		// ifconfig's second positional address was the point-to-point peer.
		alias := darwinAliasReq4{
			darwinIfReq4: request,
			Destination:  unix.RawSockaddrInet4{Len: unix.SizeofSockaddrInet4, Family: unix.AF_INET, Addr: [4]byte{255, 255, 255, 255}},
		}
		return darwinAddressIoctl(unix.AF_INET, unix.SIOCAIFADDR, unsafe.Pointer(&alias))
	}

	address, err := darwinIPv6Address(addr)
	if err != nil {
		return err
	}
	if !add {
		request := darwinIfReq6{Name: name, Address: address}
		return darwinAddressIoctl(unix.AF_INET6, darwinDeleteIPv6Address, unsafe.Pointer(&request))
	}
	// Keep the default /64 used by ifconfig for an IPv6 alias.
	alias := darwinAliasReq6{
		Name:              name,
		Address:           address,
		Mask:              unix.RawSockaddrInet6{Len: unix.SizeofSockaddrInet6, Addr: [16]byte(net.CIDRMask(64, 128))},
		ValidLifetime:     darwinInfiniteLifetime,
		PreferredLifetime: darwinInfiniteLifetime,
	}
	return darwinAddressIoctl(unix.AF_INET6, darwinAddIPv6Address, unsafe.Pointer(&alias))
}

func darwinIPv6Address(addr netip.Addr) (unix.RawSockaddrInet6, error) {
	address := unix.RawSockaddrInet6{Len: unix.SizeofSockaddrInet6, Family: unix.AF_INET6, Addr: addr.As16()}
	zone := addr.Zone()
	if zone == "" {
		return address, nil
	}
	if index, err := strconv.ParseUint(zone, 10, 32); err == nil {
		address.Scope_id = uint32(index)
		return address, nil
	}
	link, err := net.InterfaceByName(zone)
	if err != nil {
		return address, fmt.Errorf("resolve IPv6 zone %q: %w", zone, err)
	}
	address.Scope_id = uint32(link.Index)
	return address, nil
}

func darwinAddressIoctl(family int, request uintptr, data unsafe.Pointer) error {
	fd, err := unix.Socket(family, unix.SOCK_DGRAM, 0)
	if err != nil {
		return os.NewSyscallError("socket", err)
	}
	defer unix.Close(fd)
	unix.CloseOnExec(fd)
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(fd), request, uintptr(data)); errno != 0 {
		return os.NewSyscallError("ioctl", errno)
	}
	return nil
}

func PrefixToMaskString(p netip.Prefix) string {
	if !p.IsValid() {
		return "Invalid Prefix"
	}
	return net.IP(net.CIDRMask(p.Bits(), p.Addr().BitLen())).String()
}

func ConfigureRoute(_ *slog.Logger, _ polyamide.TUNDevice, ifName string, prefix netip.Prefix) error {
	if err := updateDarwinRoute(ifName, prefix, unix.RTM_ADD); err != nil {
		return fmt.Errorf("add route %s via interface %s: %w", prefix, ifName, err)
	}
	return nil
}

func RemoveRoute(_ *slog.Logger, _ polyamide.TUNDevice, ifName string, prefix netip.Prefix) error {
	if err := updateDarwinRoute(ifName, prefix, unix.RTM_DELETE); err != nil {
		return fmt.Errorf("delete route %s via interface %s: %w", prefix, ifName, err)
	}
	return nil
}

func updateDarwinRoute(ifName string, prefix netip.Prefix, op int) error {
	if !prefix.IsValid() {
		return fmt.Errorf("invalid route prefix")
	}
	link, err := net.InterfaceByName(ifName)
	if err != nil {
		return err
	}
	msg := route.RouteMessage{
		Version: unix.RTM_VERSION,
		Type:    op,
		Flags:   unix.RTF_UP | unix.RTF_STATIC,
		ID:      uintptr(os.Getpid()),
		Seq:     1,
		Addrs:   make([]route.Addr, unix.RTAX_NETMASK+1),
	}
	// An AF_LINK gateway selects the output interface for a direct route.
	msg.Addrs[unix.RTAX_GATEWAY] = &route.LinkAddr{Index: link.Index, Name: link.Name, Addr: link.HardwareAddr}
	dst := prefix.Masked().Addr()
	if dst.Is4() {
		msg.Addrs[unix.RTAX_DST] = &route.Inet4Addr{IP: dst.As4()}
		msg.Addrs[unix.RTAX_NETMASK] = &route.Inet4Addr{IP: [4]byte(net.CIDRMask(prefix.Bits(), 32))}
	} else {
		address := &route.Inet6Addr{IP: dst.As16()}
		if dst.IsLinkLocalUnicast() || dst.IsLinkLocalMulticast() || dst.IsInterfaceLocalMulticast() {
			address.ZoneID = link.Index
		}
		msg.Addrs[unix.RTAX_DST] = address
		if prefix.Bits() == 128 {
			msg.Flags |= unix.RTF_HOST
		} else {
			msg.Addrs[unix.RTAX_NETMASK] = &route.Inet6Addr{IP: [16]byte(net.CIDRMask(prefix.Bits(), 128))}
		}
	}
	data, err := msg.Marshal()
	if err != nil {
		return err
	}
	fd, err := unix.Socket(unix.AF_ROUTE, unix.SOCK_RAW, 0)
	if err != nil {
		return os.NewSyscallError("routing socket", err)
	}
	defer unix.Close(fd)
	unix.CloseOnExec(fd)
	n, err := unix.Write(fd, data)
	if err != nil {
		return os.NewSyscallError("write to routing socket", err)
	}
	if n != len(data) {
		return io.ErrShortWrite
	}
	return nil
}
