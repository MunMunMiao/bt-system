//go:build !linux && !darwin && !windows

package cli

import "net"

func readDefaultGateway() (string, net.IP) {
	return "", nil
}
