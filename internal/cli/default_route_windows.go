//go:build windows

package cli

import (
	"net"
	"unsafe"

	"golang.org/x/sys/windows"
)

func readDefaultGateway() (string, net.IP) {
	var table *windows.MibIpForwardTable2
	if err := windows.GetIpForwardTable2(windows.AF_UNSPEC, &table); err != nil {
		return "", nil
	}
	defer windows.FreeMibTable(unsafe.Pointer(table))

	var best *windows.MibIpForwardRow2
	for _, row := range table.Rows() {
		if !isDefaultPrefix(row.DestinationPrefix) {
			continue
		}
		if row.Loopback != 0 {
			continue
		}
		if best == nil || row.Metric < best.Metric {
			copyRow := row
			best = &copyRow
		}
	}
	if best == nil {
		return "", nil
	}

	gw := sockaddrInetToIP(best.NextHop)
	iface := ""
	if best.InterfaceIndex != 0 {
		ifc, err := net.InterfaceByIndex(int(best.InterfaceIndex))
		if err == nil && ifc != nil {
			iface = ifc.Name
		}
	}
	return iface, gw
}

func isDefaultPrefix(prefix windows.IpAddressPrefix) bool {
	if prefix.PrefixLength != 0 {
		return false
	}
	ip := sockaddrInetToIP(prefix.Prefix)
	if ip == nil {
		return false
	}
	return ip.Equal(net.IPv4zero) || ip.Equal(net.IPv6zero)
}

func sockaddrInetToIP(sa windows.RawSockaddrInet) net.IP {
	switch sa.Family {
	case windows.AF_INET:
		sa4 := (*windows.RawSockaddrInet4)(unsafe.Pointer(&sa))
		return net.IP(sa4.Addr[:])
	case windows.AF_INET6:
		sa6 := (*windows.RawSockaddrInet6)(unsafe.Pointer(&sa))
		return net.IP(sa6.Addr[:])
	default:
		return nil
	}
}
