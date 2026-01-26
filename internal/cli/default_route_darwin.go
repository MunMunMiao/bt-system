//go:build darwin

package cli

import (
	"net"
	"syscall"

	"golang.org/x/net/route"
)

func readDefaultGateway() (string, net.IP) {
	iface, ip := readDefaultGatewayForFamily(syscall.AF_INET)
	if ip != nil {
		return iface, ip
	}
	return readDefaultGatewayForFamily(syscall.AF_INET6)
}

func readDefaultGatewayForFamily(family int) (string, net.IP) {
	rib, err := route.FetchRIB(family, route.RIBTypeRoute, 0)
	if err != nil {
		return "", nil
	}
	msgs, err := route.ParseRIB(route.RIBTypeRoute, rib)
	if err != nil {
		return "", nil
	}
	for _, msg := range msgs {
		rm, ok := msg.(*route.RouteMessage)
		if !ok {
			continue
		}
		if rm.Flags&syscall.RTF_GATEWAY == 0 {
			continue
		}
		if !isDefaultRouteAddr(rm.Addrs[syscall.RTAX_DST]) {
			continue
		}
		gw := sockaddrIP(rm.Addrs[syscall.RTAX_GATEWAY])
		if gw == nil {
			continue
		}
		iface := ""
		if rm.Index > 0 {
			ifc, err := net.InterfaceByIndex(rm.Index)
			if err == nil && ifc != nil {
				iface = ifc.Name
			}
		}
		return iface, gw
	}
	return "", nil
}

func isDefaultRouteAddr(addr route.Addr) bool {
	if addr == nil {
		return true
	}
	switch v := addr.(type) {
	case *route.Inet4Addr:
		return net.IP(v.IP[:]).Equal(net.IPv4zero)
	case *route.Inet6Addr:
		return net.IP(v.IP[:]).Equal(net.IPv6zero)
	default:
		return false
	}
}

func sockaddrIP(addr route.Addr) net.IP {
	switch v := addr.(type) {
	case *route.Inet4Addr:
		return net.IP(v.IP[:])
	case *route.Inet6Addr:
		return net.IP(v.IP[:])
	default:
		return nil
	}
}
