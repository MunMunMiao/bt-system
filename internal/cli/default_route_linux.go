//go:build linux

package cli

import (
	"encoding/binary"
	"net"
	"os"
	"strconv"
	"strings"
)

func readDefaultGateway() (string, net.IP) {
	data, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return "", nil
	}
	lines := strings.Split(string(data), "\n")
	for i := 1; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		if fields[1] != "00000000" {
			continue
		}
		gwHex := fields[2]
		val, err := strconv.ParseUint(gwHex, 16, 32)
		if err != nil {
			continue
		}
		ip := make(net.IP, 4)
		binary.LittleEndian.PutUint32(ip, uint32(val))
		return fields[0], ip
	}
	return "", nil
}
