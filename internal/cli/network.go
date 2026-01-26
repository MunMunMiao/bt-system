package cli

import (
	"bufio"
	"context"
	"errors"
	"net"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pion/stun/v3"
)

const (
	stunProbeInterval = time.Hour
	stunServerTimeout = 2 * time.Second
	stunMaxConcurrent = 5
)

var stunServers = []string{
	"turn.cloudflare.com:3478",
	"fwa.lifesizecloud.com:3478",
	"stun.isp.net.au:3478",
	"stun.freeswitch.org:3478",
	"stun.voip.blackberry.com:3478",
	"stun.nextcloud.com:3478",
	"stun.sipnet.com:3478",
	"stun.radiojar.com:3478",
	"stun.sonetel.com:3478",
	"stun.voipgate.com:3478",
	"stun.miwifi.com:3478",
	"stun.chat.bilibili.com:3478",
	"stun.cloudflare.com:3478",
}

type networkReport struct {
	LocalIPs     []localIP           `json:"local_ips,omitempty"`
	DefaultRoute *defaultRouteReport `json:"default_route,omitempty"`
	DNS          []string            `json:"dns,omitempty"`
	PublicIP     *publicIPReport     `json:"public_ip,omitempty"`
	STUN         *stunReport         `json:"stun,omitempty"`
	NAT          *natReport          `json:"nat,omitempty"`
	Topology     *topologyReport     `json:"topology,omitempty"`
}

type localIP struct {
	Iface  string `json:"iface"`
	IP     string `json:"ip"`
	CIDR   string `json:"cidr,omitempty"`
	Family string `json:"family,omitempty"`
	Scope  string `json:"scope,omitempty"`
}

type defaultRouteReport struct {
	Iface   string `json:"iface,omitempty"`
	Gateway string `json:"gateway,omitempty"`
	SrcIP   string `json:"src_ip,omitempty"`
}

type publicIPReport struct {
	IPv4      string `json:"ipv4,omitempty"`
	IPv6      string `json:"ipv6,omitempty"`
	Source    string `json:"source,omitempty"`
	Timestamp int64  `json:"timestamp,omitempty"`
}

type stunReport struct {
	Status      string `json:"status,omitempty"`
	Server      string `json:"server,omitempty"`
	Port        int    `json:"port,omitempty"`
	Protocol    string `json:"protocol,omitempty"`
	LatencyMS   int64  `json:"latency_ms,omitempty"`
	Error       string `json:"error,omitempty"`
	LastAttempt int64  `json:"last_attempt,omitempty"`
	LastSuccess int64  `json:"last_success,omitempty"`
}

type natReport struct {
	Present      *bool  `json:"present,omitempty"`
	Type         string `json:"type,omitempty"`
	Mapping      string `json:"mapping,omitempty"`
	Filtering    string `json:"filtering,omitempty"`
	Error        string `json:"error,omitempty"`
	Layers       *int   `json:"layers,omitempty"`
	LayersMethod string `json:"layers_method,omitempty"`
}

type topologyReport struct {
	IfaceTypes []string `json:"iface_types,omitempty"`
	VPN        bool     `json:"vpn,omitempty"`
	Proxy      bool     `json:"proxy,omitempty"`
}

type stunProbeResult struct {
	Server     string
	Port       int
	Protocol   string
	PublicIP   net.IP
	PublicPort int
	LocalIP    net.IP
	Latency    time.Duration
	Timestamp  time.Time
	Mapping    string
	Filtering  string
	NatError   string
}

type stunSnapshot struct {
	Status      string
	Err         string
	LastAttempt time.Time
	LastSuccess time.Time
	Result      stunProbeResult
}

type stunManager struct {
	mu          sync.RWMutex
	status      string
	err         string
	lastAttempt time.Time
	lastSuccess time.Time
	result      stunProbeResult
}

func newStunManager() *stunManager {
	return &stunManager{status: "starting"}
}

func (s *stunManager) markAttempt() {
	s.mu.Lock()
	s.lastAttempt = time.Now()
	s.mu.Unlock()
}

func (s *stunManager) markFailure(err error) {
	s.mu.Lock()
	s.status = "unavailable"
	s.err = err.Error()
	s.lastAttempt = time.Now()
	s.result = stunProbeResult{}
	s.mu.Unlock()
}

func (s *stunManager) markSuccess(result stunProbeResult) {
	s.mu.Lock()
	s.status = "ok"
	s.err = ""
	s.lastAttempt = time.Now()
	s.lastSuccess = s.lastAttempt
	s.result = result
	s.mu.Unlock()
}

func (s *stunManager) snapshot() stunSnapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return stunSnapshot{
		Status:      s.status,
		Err:         s.err,
		LastAttempt: s.lastAttempt,
		LastSuccess: s.lastSuccess,
		Result:      s.result,
	}
}

func startStunProbeLoop(ctx context.Context, manager *stunManager) {
	probe := func() {
		manager.markAttempt()
		result, err := probeStunServers(ctx)
		if err != nil {
			manager.markFailure(err)
			return
		}
		manager.markSuccess(*result)
	}
	probe()

	ticker := time.NewTicker(stunProbeInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			probe()
		}
	}
}

func probeStunServers(ctx context.Context) (*stunProbeResult, error) {
	parent := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	type result struct {
		probe *stunProbeResult
		err   error
	}

	results := make(chan result, len(stunServers))
	sem := make(chan struct{}, stunMaxConcurrent)
	for _, server := range stunServers {
		server := server
		go func() {
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				results <- result{probe: nil, err: ctx.Err()}
				return
			}
			probe, err := stunBindingRequest(ctx, server, stunServerTimeout)
			<-sem
			results <- result{probe: probe, err: err}
		}()
	}

	var firstErr error
	for i := 0; i < len(stunServers); i++ {
		select {
		case <-ctx.Done():
			if firstErr == nil {
				firstErr = ctx.Err()
			}
			return nil, firstErr
		case res := <-results:
			if res.err == nil && res.probe != nil {
				cancel()
				mapping, filtering, natErr := stunNatBehavior(parent, net.JoinHostPort(res.probe.Server, strconv.Itoa(res.probe.Port)), stunServerTimeout)
				if natErr != nil {
					res.probe.NatError = natErr.Error()
				} else {
					if mapping != "" {
						res.probe.Mapping = mapping
					}
					if filtering != "" {
						res.probe.Filtering = filtering
					}
				}
				return res.probe, nil
			}
			if firstErr == nil && res.err != nil {
				firstErr = res.err
			}
		}
	}

	if firstErr == nil {
		firstErr = errors.New("no stun response")
	}
	return nil, firstErr
}

func stunBindingRequest(ctx context.Context, server string, timeout time.Duration) (*stunProbeResult, error) {
	dialer := net.Dialer{Timeout: timeout}
	conn, err := dialer.DialContext(ctx, "udp", server)
	if err != nil {
		return nil, err
	}
	defer conn.Close()

	msg := stun.MustBuild(stun.TransactionID, stun.BindingRequest)
	transactionID := msg.TransactionID
	start := time.Now()
	if _, err := conn.Write(msg.Raw); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(timeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	if err := conn.SetReadDeadline(deadline); err != nil {
		return nil, err
	}
	buf := make([]byte, 1500)
	var resp *stun.Message
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}
		n, err := conn.Read(buf)
		if err != nil {
			return nil, err
		}
		msgResp := &stun.Message{Raw: buf[:n]}
		if err := msgResp.Decode(); err != nil {
			continue
		}
		if msgResp.TransactionID != transactionID {
			continue
		}
		resp = msgResp
		break
	}
	latency := time.Since(start)

	var xorAddr stun.XORMappedAddress
	if err := xorAddr.GetFrom(resp); err != nil {
		var mapped stun.MappedAddress
		if err := mapped.GetFrom(resp); err != nil {
			return nil, err
		}
		xorAddr.IP = mapped.IP
		xorAddr.Port = mapped.Port
	}

	host, port := splitHostPort(server)
	probe := &stunProbeResult{
		Server:     host,
		Port:       port,
		Protocol:   "udp",
		PublicIP:   xorAddr.IP,
		PublicPort: xorAddr.Port,
		Latency:    latency,
		Timestamp:  time.Now(),
	}
	if udpAddr, ok := conn.LocalAddr().(*net.UDPAddr); ok {
		probe.LocalIP = udpAddr.IP
	}
	return probe, nil
}

var (
	errStunTimeout      = errors.New("stun response timeout")
	errStunOtherAddress = errors.New("stun server missing OTHER-ADDRESS")
)

type stunConn struct {
	conn  *net.UDPConn
	local *net.UDPAddr
}

func newStunConn(server string) (*stunConn, *net.UDPAddr, error) {
	remote, err := resolveUDPAddr(server)
	if err != nil {
		return nil, nil, err
	}
	network := "udp"
	if remote.IP.To4() != nil {
		network = "udp4"
	}
	conn, err := net.ListenUDP(network, nil)
	if err != nil {
		return nil, nil, err
	}
	local, _ := conn.LocalAddr().(*net.UDPAddr)
	return &stunConn{conn: conn, local: local}, remote, nil
}

func resolveUDPAddr(server string) (*net.UDPAddr, error) {
	if addr, err := net.ResolveUDPAddr("udp4", server); err == nil {
		return addr, nil
	}
	return net.ResolveUDPAddr("udp", server)
}

func (c *stunConn) close() {
	_ = c.conn.Close()
}

func (c *stunConn) roundTrip(ctx context.Context, msg *stun.Message, addr *net.UDPAddr, timeout time.Duration) (*stun.Message, error) {
	if err := msg.NewTransactionID(); err != nil {
		return nil, err
	}
	if _, err := c.conn.WriteTo(msg.Raw, addr); err != nil {
		return nil, err
	}

	deadline := time.Now().Add(timeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	if err := c.conn.SetReadDeadline(deadline); err != nil {
		return nil, err
	}

	buf := make([]byte, 1500)
	for {
		n, _, err := c.conn.ReadFromUDP(buf)
		if err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				return nil, errStunTimeout
			}
			return nil, err
		}
		resp := &stun.Message{Raw: buf[:n]}
		if err := resp.Decode(); err != nil {
			continue
		}
		if resp.TransactionID != msg.TransactionID {
			continue
		}
		return resp, nil
	}
}

func stunNatBehavior(ctx context.Context, server string, timeout time.Duration) (string, string, error) { //nolint:cyclop
	mapConn, remote, err := newStunConn(server)
	if err != nil {
		return "", "", err
	}
	defer mapConn.close()

	req := stun.MustBuild(stun.TransactionID, stun.BindingRequest)
	resp, err := mapConn.roundTrip(ctx, req, remote, timeout)
	if err != nil {
		return "", "", err
	}
	first := parseNatResponse(resp)
	if first.xorAddr == nil || first.otherAddr == nil {
		return "", "", errStunOtherAddress
	}

	otherUDP, err := net.ResolveUDPAddr("udp", first.otherAddr.String())
	if err != nil {
		return "", "", err
	}

	mapping := "endpoint-independent"
	if mapConn.local != nil && first.xorAddr.String() != mapConn.local.String() {
		req2 := stun.MustBuild(stun.TransactionID, stun.BindingRequest)
		otherSamePort := *otherUDP
		otherSamePort.Port = remote.Port
		resp2, err := mapConn.roundTrip(ctx, req2, &otherSamePort, timeout)
		if err != nil {
			return "", "", err
		}
		second := parseNatResponse(resp2)
		if second.xorAddr == nil {
			return "", "", errStunOtherAddress
		}
		if second.xorAddr.String() == first.xorAddr.String() {
			mapping = "endpoint-independent"
		} else {
			req3 := stun.MustBuild(stun.TransactionID, stun.BindingRequest)
			resp3, err := mapConn.roundTrip(ctx, req3, otherUDP, timeout)
			if err != nil {
				return "", "", err
			}
			third := parseNatResponse(resp3)
			if third.xorAddr == nil {
				return "", "", errStunOtherAddress
			}
			if third.xorAddr.String() == second.xorAddr.String() {
				mapping = "address-dependent"
			} else {
				mapping = "address-and-port-dependent"
			}
		}
	}

	filterConn, filterRemote, err := newStunConn(server)
	if err != nil {
		return mapping, "", err
	}
	defer filterConn.close()

	req = stun.MustBuild(stun.TransactionID, stun.BindingRequest)
	resp, err = filterConn.roundTrip(ctx, req, filterRemote, timeout)
	if err != nil {
		return mapping, "", err
	}
	filterResp := parseNatResponse(resp)
	if filterResp.otherAddr == nil {
		return mapping, "", errStunOtherAddress
	}

	filtering := ""
	req = stun.MustBuild(stun.TransactionID, stun.BindingRequest)
	req.Add(stun.AttrChangeRequest, []byte{0x00, 0x00, 0x00, 0x06})
	_, err = filterConn.roundTrip(ctx, req, filterRemote, timeout)
	if err == nil {
		filtering = "endpoint-independent"
	} else if errors.Is(err, errStunTimeout) {
		req = stun.MustBuild(stun.TransactionID, stun.BindingRequest)
		req.Add(stun.AttrChangeRequest, []byte{0x00, 0x00, 0x00, 0x02})
		_, err = filterConn.roundTrip(ctx, req, filterRemote, timeout)
		if err == nil {
			filtering = "address-dependent"
		} else if errors.Is(err, errStunTimeout) {
			filtering = "address-and-port-dependent"
		} else {
			return mapping, "", err
		}
	} else {
		return mapping, "", err
	}

	return mapping, filtering, nil
}

type natResponse struct {
	xorAddr   *stun.XORMappedAddress
	otherAddr *stun.OtherAddress
}

func parseNatResponse(msg *stun.Message) natResponse {
	resp := natResponse{
		xorAddr:   &stun.XORMappedAddress{},
		otherAddr: &stun.OtherAddress{},
	}
	if err := resp.xorAddr.GetFrom(msg); err != nil {
		resp.xorAddr = nil
	}
	if resp.xorAddr == nil {
		var mapped stun.MappedAddress
		if err := mapped.GetFrom(msg); err == nil {
			resp.xorAddr = &stun.XORMappedAddress{IP: mapped.IP, Port: mapped.Port}
		}
	}
	if err := resp.otherAddr.GetFrom(msg); err != nil {
		resp.otherAddr = nil
	}
	return resp
}

func buildNetworkReport(stunMgr *stunManager) *networkReport {
	localIPs, ifaceTypes, vpn := collectLocalIPs()
	stunSnap := stunMgr.snapshot()

	report := &networkReport{
		LocalIPs: localIPs,
		DNS:      readDNSServers(),
		Topology: &topologyReport{
			IfaceTypes: ifaceTypes,
			VPN:        vpn,
			Proxy:      proxyEnabled(),
		},
	}

	if defaultRoute := discoverDefaultRoute(localIPs, stunSnap); defaultRoute != nil {
		report.DefaultRoute = defaultRoute
	}

	if stunSnap.Status != "" {
		stunReport := &stunReport{
			Status:   stunSnap.Status,
			Server:   stunSnap.Result.Server,
			Port:     stunSnap.Result.Port,
			Protocol: stunSnap.Result.Protocol,
			Error:    stunSnap.Err,
		}
		if stunSnap.Result.Latency > 0 {
			stunReport.LatencyMS = stunSnap.Result.Latency.Milliseconds()
		}
		if !stunSnap.LastAttempt.IsZero() {
			stunReport.LastAttempt = stunSnap.LastAttempt.Unix()
		}
		if !stunSnap.LastSuccess.IsZero() {
			stunReport.LastSuccess = stunSnap.LastSuccess.Unix()
		}
		report.STUN = stunReport
	}

	if stunSnap.Result.PublicIP != nil {
		public := &publicIPReport{
			Source:    "stun",
			Timestamp: stunSnap.LastSuccess.Unix(),
		}
		if ip4 := stunSnap.Result.PublicIP.To4(); ip4 != nil {
			public.IPv4 = ip4.String()
		} else {
			public.IPv6 = stunSnap.Result.PublicIP.String()
		}
		report.PublicIP = public
		report.NAT = computeNatReport(localIPs, stunSnap.Result.PublicIP, stunSnap.Result.Mapping, stunSnap.Result.Filtering, stunSnap.Result.NatError)
	}

	if report.DefaultRoute == nil && report.PublicIP == nil && len(report.LocalIPs) == 0 {
		return nil
	}
	return report
}

func collectLocalIPs() ([]localIP, []string, bool) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, nil, false
	}

	typeSet := make(map[string]struct{})
	var ifaceTypes []string
	vpn := false
	var locals []localIP

	for _, iface := range ifaces {
		ifaceType := classifyInterface(iface)
		if ifaceType != "" && ifaceType != "loopback" {
			if _, ok := typeSet[ifaceType]; !ok {
				typeSet[ifaceType] = struct{}{}
				ifaceTypes = append(ifaceTypes, ifaceType)
			}
		}
		if ifaceType == "vpn" {
			vpn = true
		}

		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			ip, cidr := parseAddr(addr)
			if ip == nil {
				continue
			}
			locals = append(locals, localIP{
				Iface:  iface.Name,
				IP:     ip.String(),
				CIDR:   cidr,
				Family: ipFamily(ip),
				Scope:  ipScope(ip),
			})
		}
	}
	return locals, ifaceTypes, vpn
}

func parseAddr(addr net.Addr) (net.IP, string) {
	switch v := addr.(type) {
	case *net.IPNet:
		return normalizeIP(v.IP), v.String()
	case *net.IPAddr:
		return normalizeIP(v.IP), ""
	default:
		return nil, ""
	}
}

func normalizeIP(ip net.IP) net.IP {
	if ip == nil {
		return nil
	}
	if v4 := ip.To4(); v4 != nil {
		return v4
	}
	return ip
}

func ipFamily(ip net.IP) string {
	if ip.To4() != nil {
		return "ipv4"
	}
	return "ipv6"
}

func ipScope(ip net.IP) string {
	if ip == nil {
		return "unknown"
	}
	if ip.IsLoopback() {
		return "loopback"
	}
	if ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return "link-local"
	}
	if isSharedIP(ip) {
		return "shared"
	}
	if ip.IsPrivate() {
		return "private"
	}
	if ip.IsGlobalUnicast() {
		return "public"
	}
	return "unknown"
}

func isSharedIP(ip net.IP) bool {
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	return v4[0] == 100 && v4[1]&0b1100_0000 == 0b0100_0000
}

func classifyInterface(iface net.Interface) string {
	name := strings.ToLower(iface.Name)
	if iface.Flags&net.FlagLoopback != 0 {
		return "loopback"
	}
	if iface.Flags&net.FlagPointToPoint != 0 || strings.Contains(name, "tun") || strings.Contains(name, "tap") || strings.Contains(name, "wg") || strings.Contains(name, "utun") || strings.Contains(name, "ppp") {
		return "vpn"
	}
	if strings.Contains(name, "wlan") || strings.Contains(name, "wifi") || strings.HasPrefix(name, "wl") {
		return "wifi"
	}
	if strings.HasPrefix(name, "eth") || strings.HasPrefix(name, "en") {
		return "ethernet"
	}
	if strings.Contains(name, "wwan") || strings.Contains(name, "cell") {
		return "cellular"
	}
	return "other"
}

func discoverDefaultRoute(localIPs []localIP, stunSnap stunSnapshot) *defaultRouteReport {
	iface, gateway := readDefaultGateway()
	report := &defaultRouteReport{}
	if gateway != nil {
		report.Gateway = gateway.String()
	}
	if iface != "" {
		report.Iface = iface
		report.SrcIP = firstIPForIface(localIPs, iface)
	}
	if report.SrcIP == "" && stunSnap.Result.LocalIP != nil {
		report.SrcIP = stunSnap.Result.LocalIP.String()
		report.Iface = ifaceForIP(localIPs, report.SrcIP)
	}
	if report.Gateway == "" && report.Iface == "" && report.SrcIP == "" {
		return nil
	}
	return report
}

func firstIPForIface(localIPs []localIP, iface string) string {
	for _, ip := range localIPs {
		if ip.Iface == iface && ip.Scope != "loopback" {
			return ip.IP
		}
	}
	return ""
}

func ifaceForIP(localIPs []localIP, target string) string {
	for _, ip := range localIPs {
		if ip.IP == target {
			return ip.Iface
		}
	}
	return ""
}

func readDNSServers() []string {
	file, err := os.Open("/etc/resolv.conf")
	if err != nil {
		return nil
	}
	defer file.Close()

	var servers []string
	seen := make(map[string]struct{})
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0] != "nameserver" {
			continue
		}
		server := fields[1]
		if _, ok := seen[server]; ok {
			continue
		}
		seen[server] = struct{}{}
		servers = append(servers, server)
	}
	return servers
}

func proxyEnabled() bool {
	keys := []string{
		"HTTP_PROXY",
		"HTTPS_PROXY",
		"ALL_PROXY",
		"http_proxy",
		"https_proxy",
		"all_proxy",
	}
	for _, key := range keys {
		if val, ok := os.LookupEnv(key); ok && strings.TrimSpace(val) != "" {
			return true
		}
	}
	return false
}

func computeNatReport(localIPs []localIP, publicIP net.IP, mapping, filtering, natErr string) *natReport {
	if publicIP == nil {
		return nil
	}
	present := true
	if ipScope(publicIP) == "public" {
		for _, lip := range localIPs {
			if lip.IP == publicIP.String() {
				present = false
				break
			}
		}
	}
	layers := 0
	if present {
		layers = 1
		if scope := ipScope(publicIP); scope != "public" {
			layers = 2
		}
	}
	report := &natReport{
		Present:      &present,
		Layers:       &layers,
		LayersMethod: "heuristic",
	}
	if mapping != "" {
		report.Mapping = mapping
	}
	if filtering != "" {
		report.Filtering = filtering
	}
	if natErr != "" {
		report.Error = natErr
	}
	if !present {
		report.Type = "none"
	} else if mapping != "" || filtering != "" {
		report.Type = natTypeFromBehaviors(mapping, filtering)
	} else {
		report.Type = "unknown"
	}
	return report
}

func natTypeFromBehaviors(mapping, filtering string) string {
	switch mapping {
	case "endpoint-independent":
		switch filtering {
		case "endpoint-independent":
			return "full-cone"
		case "address-dependent":
			return "restricted"
		case "address-and-port-dependent":
			return "port-restricted"
		default:
			return "unknown"
		}
	case "address-and-port-dependent":
		return "symmetric"
	default:
		return "unknown"
	}
}

func splitHostPort(addr string) (string, int) {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return addr, 3478
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return host, 3478
	}
	return host, port
}
