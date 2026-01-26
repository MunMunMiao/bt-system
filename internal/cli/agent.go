package cli

import (
	"bytes"
	"container/list"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/anacrolix/dht/v2"
	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/denisbrodbeck/machineid"
	"github.com/spf13/cobra"

	"bt-system/internal/config"
)

type agentConfig struct {
	Host             string
	Token            string
	Name             string
	Heartbeat        time.Duration
	DHTAddr          string
	PublicIP         string
	DHTCachePath     string
	DHTExtraAddrs    string
	BTListenAddr     string
	Install          bool
	SystemdUser      string
	SystemdBinPath   string
	SystemdUnitPath  string
	SystemdCachePath string
}

var agentCfg agentConfig

const defaultFetchTimeout = 2 * time.Hour
const metadataAttemptTimeout = 20 * time.Minute
const metadataRetryBackoff = 1 * time.Minute
const dhtPeerQueryTimeout = 25 * time.Second
const dhtPeerPumpInterval = 10 * time.Second
const trackerAnnounceTimeout = 15 * time.Minute

var defaultTrackers = []string{
	"udp://tracker.opentrackr.org:1337/announce",
	"udp://open.stealth.si:80/announce",
	"udp://exodus.desync.com:6969/announce",
	"udp://tracker.torrent.eu.org:451/announce",
	"udp://tracker.openbittorrent.com:6969/announce",
	"udp://open.demonii.com:1337/announce",
	"https://tracker.opentrackr.org:443/announce",
	"http://tracker.opentrackr.org:1337/announce",
	"http://tracker1.bt.moack.co.kr:80/announce",
	"http://tracker2.dler.org:80/announce",
	"https://tracker.bt4g.com:443/announce",
	"http://tracker.bittorrent.am:80/announce",
}

const trackerPumpInterval = 2 * time.Minute

type snifferManager struct {
	mu          sync.RWMutex
	server      *dht.Server
	extra       []*dht.Server
	status      string
	lastErr     string
	retries     int
	lastAttempt time.Time
	lastSuccess time.Time
}

func newSnifferManager() *snifferManager {
	return &snifferManager{status: "starting"}
}

func (s *snifferManager) markFailure(err error) {
	now := time.Now()
	s.mu.Lock()
	s.status = "retrying"
	s.lastErr = err.Error()
	s.retries++
	s.lastAttempt = now
	s.mu.Unlock()
}

func (s *snifferManager) markSuccess(server *dht.Server) {
	now := time.Now()
	s.mu.Lock()
	s.server = server
	s.status = "running"
	s.lastErr = ""
	s.lastAttempt = now
	s.lastSuccess = now
	s.mu.Unlock()
}

func (s *snifferManager) markStopped() {
	s.mu.Lock()
	s.server = nil
	s.extra = nil
	s.status = "stopped"
	s.mu.Unlock()
}

func (s *snifferManager) addExtra(server *dht.Server) {
	if server == nil {
		return
	}
	s.mu.Lock()
	s.extra = append(s.extra, server)
	s.mu.Unlock()
}

func (s *snifferManager) snapshot() (server *dht.Server, status, lastErr string, retries int, lastAttempt, lastSuccess time.Time) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.server, s.status, s.lastErr, s.retries, s.lastAttempt, s.lastSuccess
}

func (s *snifferManager) servers() []*dht.Server {
	s.mu.RLock()
	defer s.mu.RUnlock()
	count := len(s.extra)
	if s.server != nil {
		count++
	}
	servers := make([]*dht.Server, 0, count)
	if s.server != nil {
		servers = append(servers, s.server)
	}
	if len(s.extra) > 0 {
		servers = append(servers, s.extra...)
	}
	return servers
}

var agentCmd = &cobra.Command{
	Use:   "agent",
	Short: "Start the edge agent",
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg := config.Load("agent", cmd.Flags())
		agentCfg.Host = cfg.AgentRegisterHost
		agentCfg.Token = cfg.AgentRegisterKey
		if cfg.AgentName != "" {
			agentCfg.Name = cfg.AgentName
		}
		if cfg.AgentHeartbeat > 0 {
			agentCfg.Heartbeat = cfg.AgentHeartbeat
		}
		if cfg.AgentDHTAddr != "" {
			agentCfg.DHTAddr = cfg.AgentDHTAddr
		}
		if cfg.AgentPublicIP != "" {
			agentCfg.PublicIP = cfg.AgentPublicIP
		}
		if cfg.AgentDHTCachePath != "" {
			agentCfg.DHTCachePath = cfg.AgentDHTCachePath
		}
		if cfg.AgentDHTExtraAddrs != "" {
			agentCfg.DHTExtraAddrs = cfg.AgentDHTExtraAddrs
		}
		if cfg.AgentBTListenAddr != "" {
			agentCfg.BTListenAddr = cfg.AgentBTListenAddr
		}
		if agentCfg.Install {
			return installAgent()
		}
		return runAgent()
	},
}

func init() {
	agentCmd.Flags().String("config", "", "Path to config file (overrides CONFIG_FILE)")
	agentCmd.Flags().String("log-level", "", "Log level: debug|info|warn|error")
	agentCmd.Flags().String("log-format", "", "Log format: text|json")
	agentCmd.Flags().StringVar(&agentCfg.Host, "host", "http://localhost:8080", "Core API server base URL")
	agentCmd.Flags().StringVar(&agentCfg.Token, "key", "", "Agent registration token (PSK)")
	agentCmd.Flags().StringVar(&agentCfg.Name, "name", "", "Agent display name (optional)")
	agentCmd.Flags().DurationVar(&agentCfg.Heartbeat, "heartbeat", 10*time.Second, "Heartbeat interval")
	agentCmd.Flags().StringVar(&agentCfg.DHTAddr, "dht-addr", "", "DHT listen address (udp)")
	agentCmd.Flags().StringVar(&agentCfg.PublicIP, "public-ip", "", "Public IP for DHT security")
	agentCmd.Flags().StringVar(&agentCfg.DHTCachePath, "dht-cache", "", "DHT cache file path")
	agentCmd.Flags().StringVar(&agentCfg.DHTExtraAddrs, "dht-extra-addr", "", "Extra DHT listen addresses (comma-separated)")
	agentCmd.Flags().StringVar(&agentCfg.BTListenAddr, "bt-listen", "", "BitTorrent listen address")
	agentCmd.Flags().BoolVar(&agentCfg.Install, "install", false, "Install as systemd service (Linux only)")
}

type registerResponse struct {
	AgentID        string   `json:"agent_id"`
	SessionKey     string   `json:"session_key"`
	BootstrapNodes []string `json:"bootstrap_nodes"`
}

type heartbeatResponse struct {
	Status string        `json:"status"`
	Tasks  []taskPayload `json:"tasks"`
}

type reportResponse struct {
	FetchMetadata bool `json:"fetch_metadata"`
}

type taskPayload struct {
	ID      string          `json:"id"`
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

type fetchMetadataPayload struct {
	InfoHash string   `json:"infohash"`
	Trackers []string `json:"trackers,omitempty"`
}

func splitComma(value string) []string {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	parts := strings.Split(value, ",")
	items := make([]string, 0, len(parts))
	for _, part := range parts {
		item := strings.TrimSpace(part)
		if item == "" {
			continue
		}
		items = append(items, item)
	}
	return items
}

func normalizeListenAddr(addr string) string {
	addr = strings.TrimSpace(addr)
	if strings.HasPrefix(addr, "0.0.0.0:") {
		return ":" + strings.TrimPrefix(addr, "0.0.0.0:")
	}
	return addr
}

func mergeTrackers(trackers []string) []string {
	seen := make(map[string]struct{})
	merged := make([]string, 0, len(trackers)+len(defaultTrackers))
	for _, tr := range trackers {
		item := strings.TrimSpace(tr)
		if item == "" {
			continue
		}
		if _, ok := seen[item]; ok {
			continue
		}
		seen[item] = struct{}{}
		merged = append(merged, item)
	}
	for _, tr := range defaultTrackers {
		if _, ok := seen[tr]; ok {
			continue
		}
		seen[tr] = struct{}{}
		merged = append(merged, tr)
	}
	return merged
}

func newTorrentClient(listenAddrs []string) (*torrent.Client, string, error) {
	if len(listenAddrs) == 0 {
		listenAddrs = []string{""}
	}
	var lastErr error
	for _, addr := range listenAddrs {
		addr = normalizeListenAddr(addr)
		cfg := torrent.NewDefaultClientConfig()
		cfg.EstablishedConnsPerTorrent = 200
		cfg.HalfOpenConnsPerTorrent = 100
		cfg.TotalHalfOpenConns = 400
		cfg.TorrentPeersHighWater = 4000
		cfg.TorrentPeersLowWater = 400
		cfg.DisableIPv6 = true
		if addr != "" {
			cfg.SetListenAddr(addr)
		}
		if agentCfg.PublicIP != "" {
			if ip := net.ParseIP(agentCfg.PublicIP); ip != nil {
				cfg.PublicIp4 = ip
			}
		}
		client, err := torrent.NewClient(cfg)
		if err == nil {
			return client, addr, nil
		}
		lastErr = err
		slog.Warn("bt listen failed", "addr", addr, "err", err)
	}
	if lastErr == nil {
		lastErr = errors.New("bt listen failed")
	}
	return nil, "", lastErr
}

func runTrackerPump(ctx context.Context, t *torrent.Torrent, trackers []string, infohash string, attempt int) {
	if t == nil || len(trackers) == 0 {
		return
	}
	ticker := time.NewTicker(trackerPumpInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			t.ModifyTrackers([][]string{trackers})
			slog.Debug("tracker announce pump", "infohash", infohash, "attempt", attempt, "count", len(trackers))
		}
	}
}

func runAgent() error {
	if agentCfg.Token == "" {
		agentCfg.Token = os.Getenv("BT_AGENT_REGISTER_KEY")
	}
	if agentCfg.Token == "" {
		return errors.New("--key is required")
	}
	if agentCfg.DHTAddr == "" {
		agentCfg.DHTAddr = os.Getenv("BT_AGENT_DHT_ADDR")
	}
	if agentCfg.PublicIP == "" {
		agentCfg.PublicIP = os.Getenv("BT_AGENT_PUBLIC_IP")
	}
	if agentCfg.DHTCachePath == "" {
		agentCfg.DHTCachePath = os.Getenv("BT_AGENT_DHT_CACHE_PATH")
	}
	if agentCfg.DHTExtraAddrs == "" {
		agentCfg.DHTExtraAddrs = os.Getenv("BT_AGENT_DHT_EXTRA_ADDRS")
	}
	if agentCfg.BTListenAddr == "" {
		agentCfg.BTListenAddr = os.Getenv("BT_AGENT_BT_LISTEN_ADDR")
	}
	agentCfg.BTListenAddr = normalizeListenAddr(agentCfg.BTListenAddr)
	if agentCfg.Name == "" {
		hostname, err := os.Hostname()
		if err != nil || hostname == "" {
			agentCfg.Name = "agent"
		} else {
			agentCfg.Name = hostname
		}
	}
	if agentCfg.Heartbeat <= 0 {
		agentCfg.Heartbeat = 10 * time.Second
	}
	deviceID, err := machineid.ID()
	if err != nil {
		return fmt.Errorf("device id: %w", err)
	}

	hostInfo, err := buildHostInfo()
	if err != nil {
		return err
	}
	registerResp, err := registerAgent(hostInfo, deviceID)
	if err != nil {
		return err
	}
	slog.Info("agent registered", "agent_id", registerResp.AgentID, "session_key", registerResp.SessionKey)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	listenAddrs := splitComma(agentCfg.BTListenAddr)
	client, listenAddr, err := newTorrentClient(listenAddrs)
	if err != nil {
		return err
	}
	slog.Info("bt client started", "listen", listenAddr)
	defer client.Close()

	sniffer := newSnifferManager()
	fetchQueue := make(chan string, 256)
	startFastFetchWorkers(ctx, client, registerResp.SessionKey, fetchQueue, sniffer)
	go startSnifferWithRetry(ctx, sniffer, registerResp.SessionKey, registerResp.BootstrapNodes, fetchQueue)
	extraAddrs := splitComma(agentCfg.DHTExtraAddrs)
	if len(extraAddrs) > 0 {
		go startExtraDhtServers(ctx, sniffer, registerResp.SessionKey, registerResp.BootstrapNodes, fetchQueue, extraAddrs)
	}
	go logAgentSummary(ctx, sniffer, time.Now())
	stunMgr := newStunManager()
	go startStunProbeLoop(ctx, stunMgr)

	wg := sync.WaitGroup{}
	wg.Add(1)
	go func() {
		defer wg.Done()
		heartbeatLoop(ctx, registerResp.SessionKey, client, sniffer, stunMgr)
	}()

	<-ctx.Done()
	wg.Wait()
	return nil
}

func registerAgent(hostInfo json.RawMessage, deviceID string) (*registerResponse, error) {
	payload := map[string]any{
		"device_id": deviceID,
		"name":      agentCfg.Name,
		"token":     agentCfg.Token,
		"host_info": json.RawMessage(hostInfo),
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	respBody, status, err := postJSON(agentCfg.Host+"/v1/agent/register", data, nil)
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("register failed: status=%d body=%s", status, strings.TrimSpace(string(respBody)))
	}
	var resp registerResponse
	if err := json.Unmarshal(respBody, &resp); err != nil {
		return nil, err
	}
	if resp.SessionKey == "" {
		return nil, errors.New("missing session_key in response")
	}
	return &resp, nil
}

func heartbeatLoop(ctx context.Context, sessionKey string, client *torrent.Client, sniffer *snifferManager, stunMgr *stunManager) {
	ticker := time.NewTicker(agentCfg.Heartbeat)
	defer ticker.Stop()
	start := time.Now()
	loggedOK := false
	lastFailed := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			metrics := buildMetrics(start, sniffer, stunMgr)
			tasks, err := postHeartbeat(sessionKey, metrics)
			if err != nil {
				slog.Warn("heartbeat failed", "err", err)
				lastFailed = true
				continue
			}
			if !loggedOK || lastFailed {
				slog.Info("heartbeat ok", "tasks", len(tasks), "sniffer_status", metrics["sniffer_status"], "dht_nodes", metrics["dht_nodes"])
				loggedOK = true
				lastFailed = false
			}
			for _, task := range tasks {
				handleTask(ctx, sessionKey, client, task, sniffer)
			}
		}
	}
}

func logAgentSummary(ctx context.Context, sniffer *snifferManager, start time.Time) {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			server, status, _, _, _, _ := sniffer.snapshot()
			nodes := 0
			if server != nil {
				nodes = server.Stats().Nodes
			}
			lastReport := agentStats.lastReportUnix.Load()
			lastReportAgo := int64(0)
			if lastReport > 0 {
				lastReportAgo = int64(time.Since(time.Unix(lastReport, 0)).Seconds())
			}
			slog.Info("agent summary",
				"uptime_seconds", int(time.Since(start).Seconds()),
				"sniffer_status", status,
				"dht_nodes", nodes,
				"report_received", agentStats.announceReceived.Load(),
				"report_deduped", agentStats.announceDeduped.Load(),
				"report_sent_ok", agentStats.reportSentOK.Load(),
				"report_sent_fail", agentStats.reportSentFail.Load(),
				"fetch_queued", agentStats.fetchQueued.Load(),
				"fetch_queue_full", agentStats.fetchQueueFull.Load(),
				"metadata_start", agentStats.metadataStart.Load(),
				"metadata_success", agentStats.metadataSuccess.Load(),
				"metadata_fail", agentStats.metadataFail.Load(),
				"last_report_ago_seconds", lastReportAgo,
			)
		}
	}
}

func logTorrentStats(t *torrent.Torrent, infohash string, attempt int, label string) {
	if t == nil {
		return
	}
	stats := t.Stats()
	slog.Debug("metadata peer stats",
		"infohash", infohash,
		"attempt", attempt,
		"label", label,
		"total_peers", stats.TotalPeers,
		"pending_peers", stats.PendingPeers,
		"active_peers", stats.ActivePeers,
		"half_open_peers", stats.HalfOpenPeers,
		"connected_seeders", stats.ConnectedSeeders,
		"pieces_complete", stats.PiecesComplete,
		"metadata_chunks", stats.MetadataChunksRead.Int64(),
		"bytes_read", stats.BytesRead.Int64(),
		"bytes_written", stats.BytesWritten.Int64(),
	)
}

func runDhtPeerPump(ctx context.Context, sniffer *snifferManager, infohash string, t *torrent.Torrent, attempt int) {
	if sniffer == nil || t == nil {
		return
	}
	ticker := time.NewTicker(dhtPeerPumpInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		servers := sniffer.servers()
		if len(servers) == 0 {
			slog.Debug("dht peer pump idle", "infohash", infohash, "attempt", attempt)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			continue
		}
		queryCtx, cancel := context.WithTimeout(ctx, dhtPeerQueryTimeout)
		seen, added := fetchDhtPeersOnce(queryCtx, servers, infohash, t, attempt)
		cancel()
		if seen > 0 || added > 0 {
			slog.Debug("dht peer pump cycle", "infohash", infohash, "attempt", attempt, "seen", seen, "added", added)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func fetchDhtPeersOnce(ctx context.Context, servers []*dht.Server, infohash string, t *torrent.Torrent, attempt int) (int, int) {
	if len(servers) == 0 {
		return 0, 0
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	seenTotal := 0
	addedTotal := 0
	for _, server := range servers {
		if server == nil {
			continue
		}
		wg.Add(1)
		go func(s *dht.Server) {
			defer wg.Done()
			seen, added := fetchDhtPeersFromServer(ctx, s, infohash, t, attempt)
			if seen > 0 || added > 0 {
				mu.Lock()
				seenTotal += seen
				addedTotal += added
				mu.Unlock()
			}
		}(server)
	}
	wg.Wait()
	return seenTotal, addedTotal
}

func fetchDhtPeersFromServer(ctx context.Context, server *dht.Server, infohash string, t *torrent.Torrent, attempt int) (int, int) {
	if server == nil {
		return 0, 0
	}
	if stats := server.Stats(); stats.Nodes < 50 {
		ctxBoost, cancel := context.WithTimeout(ctx, 30*time.Second)
		_, err := server.BootstrapContext(ctxBoost)
		cancel()
		if err != nil {
			slog.Warn("dht bootstrap failed", "infohash", infohash, "attempt", attempt, "addr", server.Addr().String(), "err", err)
		} else {
			slog.Debug("dht bootstrap done", "infohash", infohash, "attempt", attempt, "addr", server.Addr().String(), "nodes", server.Stats().Nodes)
		}
	}
	ih := metainfo.NewHashFromHex(infohash)
	announce, err := server.AnnounceTraversal(ih)
	if err != nil {
		slog.Warn("dht get peers start failed", "infohash", infohash, "attempt", attempt, "addr", server.Addr().String(), "err", err)
		return 0, 0
	}
	defer announce.Close()
	seen := 0
	addedTotal := 0
	for {
		select {
		case <-ctx.Done():
			return seen, addedTotal
		case peersValues, ok := <-announce.Peers:
			if !ok {
				return seen, addedTotal
			}
			slog.Debug("dht get peers response", "infohash", infohash, "attempt", attempt, "addr", server.Addr().String(), "node", peersValues.NodeInfo.Addr.String(), "peers", len(peersValues.Peers))
			if len(peersValues.Peers) == 0 {
				continue
			}
			peers := make([]torrent.PeerInfo, 0, len(peersValues.Peers))
			for _, peer := range peersValues.Peers {
				if peer.IP == nil || peer.Port == 0 {
					continue
				}
				var info torrent.PeerInfo
				info.FromPex(peer, 0)
				info.Source = torrent.PeerSourceDhtGetPeers
				peers = append(peers, info)
			}
			if len(peers) == 0 {
				continue
			}
			added := t.AddPeers(peers)
			seen += len(peers)
			addedTotal += added
			slog.Debug("dht peers injected", "infohash", infohash, "attempt", attempt, "addr", server.Addr().String(), "peers", len(peers), "added", added)
		}
	}
}

func handleTask(ctx context.Context, sessionKey string, client *torrent.Client, task taskPayload, sniffer *snifferManager) {
	switch task.Type {
	case "fetch_metadata":
		var payload fetchMetadataPayload
		if err := json.Unmarshal(task.Payload, &payload); err != nil {
			_ = postTaskResult(sessionKey, task.ID, "failed", "invalid payload")
			return
		}
		if err := fetchMetadata(ctx, client, sessionKey, task.ID, payload.InfoHash, payload.Trackers, sniffer); err != nil {
			_ = postTaskResult(sessionKey, task.ID, "failed", err.Error())
			return
		}
		_ = postTaskResult(sessionKey, task.ID, "completed", "")
	default:
		_ = postTaskResult(sessionKey, task.ID, "failed", "unsupported task type")
	}
}

func fetchMetadata(ctx context.Context, client *torrent.Client, sessionKey, taskID, infohash string, trackers []string, sniffer *snifferManager) error {
	if infohash == "" {
		agentStats.metadataFail.Add(1)
		return errors.New("missing infohash")
	}
	source := "task"
	if taskID == "" {
		source = "fast"
	}
	agentStats.metadataStart.Add(1)
	success := false
	defer func() {
		if success {
			agentStats.metadataSuccess.Add(1)
		} else {
			agentStats.metadataFail.Add(1)
		}
	}()
	deadline := time.Now().Add(defaultFetchTimeout)
	for attempt := 1; ; attempt++ {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			slog.Warn("metadata fetch exhausted", "infohash", infohash, "task_id", taskID, "source", source, "attempts", attempt-1)
			return errors.New("metadata fetch timeout")
		}
		attemptTimeout := metadataAttemptTimeout
		if remaining < attemptTimeout {
			attemptTimeout = remaining
		}
		if attemptTimeout > trackerAnnounceTimeout {
			attemptTimeout = trackerAnnounceTimeout
		}
		slog.Info("metadata fetch attempt", "infohash", infohash, "task_id", taskID, "source", source, "attempt", attempt, "timeout", attemptTimeout)
		slog.Debug("metadata add magnet", "infohash", infohash, "task_id", taskID, "attempt", attempt)
		magnet := fmt.Sprintf("magnet:?xt=urn:btih:%s", infohash)
		t, err := client.AddMagnet(magnet)
		if err != nil {
			slog.Warn("metadata add magnet failed", "infohash", infohash, "task_id", taskID, "attempt", attempt, "err", err)
		} else {
			slog.Debug("metadata magnet added", "infohash", infohash, "torrent_infohash", t.InfoHash().HexString(), "attempt", attempt)
			mergedTrackers := mergeTrackers(trackers)
			if len(mergedTrackers) > 0 {
				t.AddTrackers([][]string{mergedTrackers})
				slog.Debug("metadata trackers added", "infohash", infohash, "attempt", attempt, "count", len(mergedTrackers))
			}
			attemptCtx, cancelAttempt := context.WithTimeout(ctx, attemptTimeout)
			if len(mergedTrackers) > 0 {
				go runTrackerPump(attemptCtx, t, mergedTrackers, infohash, attempt)
			}
			go runDhtPeerPump(attemptCtx, sniffer, infohash, t, attempt)
			logTorrentStats(t, infohash, attempt, "start")
			attemptTimer := time.NewTimer(attemptTimeout)
			statsTicker := time.NewTicker(30 * time.Second)
			attemptDone := false
			for !attemptDone {
				select {
				case <-t.GotInfo():
					statsTicker.Stop()
					attemptTimer.Stop()
					cancelAttempt()
					logTorrentStats(t, infohash, attempt, "got_info")
					mi := t.Metainfo()
					if info := t.Info(); info != nil {
						fileCount := len(info.Files)
						if fileCount == 0 {
							fileCount = 1
						}
						slog.Debug("metadata got info", "infohash", infohash, "attempt", attempt, "name", info.Name, "files", fileCount, "total_size", info.TotalLength(), "piece_length", info.PieceLength)
					} else {
						slog.Debug("metadata got info", "infohash", infohash, "attempt", attempt, "info", "nil")
					}
					buf := &bytes.Buffer{}
					if err := bencode.NewEncoder(buf).Encode(mi); err != nil {
						slog.Warn("metadata encode failed", "infohash", infohash, "task_id", taskID, "attempt", attempt, "err", err)
						attemptDone = true
						break
					}
					slog.Debug("metadata encoded", "infohash", infohash, "attempt", attempt, "bytes", buf.Len())
					payload := map[string]any{
						"infohash": infohash,
						"raw_file": base64.StdEncoding.EncodeToString(buf.Bytes()),
					}
					body, _ := json.Marshal(payload)
					_, status, err := postJSON(agentCfg.Host+"/v1/agent/metadata", body, map[string]string{"X-Agent-Session": sessionKey})
					if err != nil {
						slog.Warn("metadata upload failed", "infohash", infohash, "task_id", taskID, "attempt", attempt, "err", err)
						attemptDone = true
						break
					}
					if status < 200 || status >= 300 {
						slog.Warn("metadata upload rejected", "infohash", infohash, "task_id", taskID, "attempt", attempt, "status", status)
						attemptDone = true
						break
					}
					slog.Debug("metadata upload response", "infohash", infohash, "attempt", attempt, "status", status)
					slog.Info("metadata uploaded", "infohash", infohash, "task_id", taskID, "source", source, "attempt", attempt)
					success = true
					cancelAttempt()
					t.Drop()
					return nil
				case <-attemptTimer.C:
					statsTicker.Stop()
					cancelAttempt()
					logTorrentStats(t, infohash, attempt, "timeout")
					slog.Warn("metadata attempt timeout", "infohash", infohash, "task_id", taskID, "attempt", attempt)
					attemptDone = true
				case <-statsTicker.C:
					logTorrentStats(t, infohash, attempt, "tick")
				case <-ctx.Done():
					statsTicker.Stop()
					attemptTimer.Stop()
					cancelAttempt()
					t.Drop()
					return ctx.Err()
				}
			}
			cancelAttempt()
			t.Drop()
		}
		if remaining <= metadataRetryBackoff {
			slog.Warn("metadata fetch exhausted", "infohash", infohash, "task_id", taskID, "source", source, "attempts", attempt)
			return errors.New("metadata fetch timeout")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(metadataRetryBackoff):
		}
	}
}

func postHeartbeat(sessionKey string, metrics map[string]any) ([]taskPayload, error) {
	body, _ := json.Marshal(map[string]any{"metrics": metrics})
	respBody, status, err := postJSON(agentCfg.Host+"/v1/agent/heartbeat", body, map[string]string{"X-Agent-Session": sessionKey})
	if err != nil {
		return nil, err
	}
	if status < 200 || status >= 300 {
		return nil, fmt.Errorf("heartbeat failed: status=%d", status)
	}
	var resp heartbeatResponse
	if err := json.Unmarshal(respBody, &resp); err != nil {
		return nil, err
	}
	return resp.Tasks, nil
}

func postTaskResult(sessionKey, taskID, status, errMsg string) error {
	payload := map[string]any{
		"task_id":       taskID,
		"status":        status,
		"error_message": errMsg,
	}
	body, _ := json.Marshal(payload)
	_, code, err := postJSON(agentCfg.Host+"/v1/agent/task/result", body, map[string]string{"X-Agent-Session": sessionKey})
	if err != nil {
		return err
	}
	if code < 200 || code >= 300 {
		return fmt.Errorf("task result failed: status=%d", code)
	}
	return nil
}

func startSnifferWithRetry(ctx context.Context, sniffer *snifferManager, sessionKey string, bootstrap []string, fetchQueue chan<- string) {
	const (
		initialBackoff = 2 * time.Second
		maxBackoff     = 1 * time.Minute
	)
	backoff := initialBackoff
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}

		server, err := startSniffer(ctx, sessionKey, bootstrap, fetchQueue)
		if err == nil {
			sniffer.markSuccess(server)
			addr := ""
			if server != nil && server.Addr() != nil {
				addr = server.Addr().String()
			}
			stats := server.Stats()
			slog.Info("dht sniffer started", "addr", addr, "nodes", stats.Nodes)
			<-ctx.Done()
			sniffer.markStopped()
			server.Close()
			return
		}
		sniffer.markFailure(err)
		slog.Warn("dht sniff error", "err", err, "retry_in", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

func startSniffer(ctx context.Context, sessionKey string, bootstrap []string, fetchQueue chan<- string) (*dht.Server, error) {
	cacheBase := resolveDhtCacheBase()
	cachePath := cachePathForAddr(cacheBase, agentCfg.DHTAddr)
	return startDhtServer(ctx, sessionKey, bootstrap, fetchQueue, agentCfg.DHTAddr, cachePath)
}

func startExtraDhtServers(ctx context.Context, sniffer *snifferManager, sessionKey string, bootstrap []string, fetchQueue chan<- string, addrs []string) {
	if len(addrs) == 0 {
		return
	}
	cacheBase := resolveDhtCacheBase()
	for _, addr := range addrs {
		addr := strings.TrimSpace(addr)
		if addr == "" {
			continue
		}
		go func() {
			const (
				initialBackoff = 2 * time.Second
				maxBackoff     = 1 * time.Minute
			)
			backoff := initialBackoff
			for {
				select {
				case <-ctx.Done():
					return
				default:
				}
				cachePath := cachePathForAddr(cacheBase, addr)
				server, err := startDhtServer(ctx, sessionKey, bootstrap, fetchQueue, addr, cachePath)
				if err == nil {
					sniffer.addExtra(server)
					addrStr := ""
					if server != nil && server.Addr() != nil {
						addrStr = server.Addr().String()
					}
					stats := server.Stats()
					slog.Info("dht extra server started", "addr", addrStr, "nodes", stats.Nodes)
					<-ctx.Done()
					server.Close()
					return
				}
				slog.Warn("dht extra server error", "addr", addr, "err", err, "retry_in", backoff)
				select {
				case <-ctx.Done():
					return
				case <-time.After(backoff):
				}
				backoff *= 2
				if backoff > maxBackoff {
					backoff = maxBackoff
				}
			}
		}()
	}
}

func resolveDhtCacheBase() string {
	cachePath := agentCfg.DHTCachePath
	if cachePath == "" {
		cachePath = agentCfg.SystemdCachePath
	}
	if cachePath == "" {
		cachePath = "/tmp/bt-agent-dht.cache"
	}
	return cachePath
}

func cachePathForAddr(base, addr string) string {
	if base == "" || addr == "" {
		return base
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		return base
	}
	return fmt.Sprintf("%s-%s", base, port)
}

func startDhtServer(ctx context.Context, sessionKey string, bootstrap []string, fetchQueue chan<- string, addr string, cachePath string) (*dht.Server, error) {
	config := dht.NewDefaultServerConfig()
	var conn net.PacketConn
	if addr != "" {
		var err error
		conn, err = net.ListenPacket("udp", addr)
		if err != nil {
			return nil, err
		}
		config.Conn = conn
	}
	if agentCfg.PublicIP != "" {
		ip := net.ParseIP(agentCfg.PublicIP)
		if ip == nil {
			if conn != nil {
				_ = conn.Close()
			}
			return nil, fmt.Errorf("invalid public ip: %s", agentCfg.PublicIP)
		}
		config.PublicIP = ip
	}
	config.OnAnnouncePeer = func(infoHash metainfo.Hash, ip net.IP, port int, portOk bool) {
		reportInfohash(sessionKey, infoHash, fetchQueue)
	}
	config.StartingNodes = func() ([]dht.Addr, error) {
		var addrs []dht.Addr
		if cached, err := dht.ReadNodesFromFile(cachePath); err == nil {
			slog.Debug("dht cache loaded", "path", cachePath, "nodes", len(cached))
			for _, node := range cached {
				addrs = append(addrs, dht.NewAddr(node.Addr.UDP()))
			}
		} else {
			slog.Debug("dht cache missing", "path", cachePath, "err", err)
		}
		if len(bootstrap) > 0 {
			resolved, err := dht.ResolveHostPorts(bootstrap)
			if err == nil {
				addrs = append(addrs, resolved...)
			}
		}
		if len(addrs) == 0 {
			return dht.GlobalBootstrapAddrs("udp")
		}
		return addrs, nil
	}
	server, err := dht.NewServer(config)
	if err != nil {
		if conn != nil {
			_ = conn.Close()
		}
		return nil, err
	}
	go func() {
		_, _ = server.BootstrapContext(ctx)
	}()
	go func() {
		cacheTicker := time.NewTicker(10 * time.Minute)
		defer cacheTicker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-cacheTicker.C:
				nodes := server.Nodes()
				if err := dht.WriteNodesToFile(nodes, cachePath); err != nil {
					slog.Debug("dht cache write failed", "path", cachePath, "err", err)
				} else {
					slog.Debug("dht cache saved", "path", cachePath, "nodes", len(nodes))
				}
			}
		}
	}()
	go func() {
		<-ctx.Done()
		_ = dht.WriteNodesToFile(server.Nodes(), cachePath)
	}()
	return server, nil
}

var reportCache = struct {
	mu    sync.Mutex
	cap   int
	ttl   time.Duration
	order *list.List
	items map[string]*list.Element
}{
	cap:   50000,
	ttl:   time.Hour,
	order: list.New(),
	items: map[string]*list.Element{},
}

type reportEntry struct {
	hash string
	at   time.Time
}

type agentCounters struct {
	announceReceived atomic.Int64
	announceDeduped  atomic.Int64
	reportSentOK     atomic.Int64
	reportSentFail   atomic.Int64
	fetchQueued      atomic.Int64
	fetchQueueFull   atomic.Int64
	metadataStart    atomic.Int64
	metadataSuccess  atomic.Int64
	metadataFail     atomic.Int64
	lastReportUnix   atomic.Int64
}

var agentStats agentCounters

func reportInfohash(sessionKey string, infoHash metainfo.Hash, fetchQueue chan<- string) {
	hexHash := fmt.Sprintf("%x", infoHash[:])
	agentStats.announceReceived.Add(1)
	reportCache.mu.Lock()
	now := time.Now()
	if el, ok := reportCache.items[hexHash]; ok {
		entry := el.Value.(*reportEntry)
		if now.Sub(entry.at) < reportCache.ttl {
			agentStats.announceDeduped.Add(1)
			reportCache.order.MoveToFront(el)
			reportCache.mu.Unlock()
			return
		}
		entry.at = now
		reportCache.order.MoveToFront(el)
	} else {
		el := reportCache.order.PushFront(&reportEntry{hash: hexHash, at: now})
		reportCache.items[hexHash] = el
		if reportCache.order.Len() > reportCache.cap {
			tail := reportCache.order.Back()
			if tail != nil {
				reportCache.order.Remove(tail)
				delete(reportCache.items, tail.Value.(*reportEntry).hash)
			}
		}
	}
	reportCache.mu.Unlock()
	payload := map[string]any{"infohash": hexHash}
	body, _ := json.Marshal(payload)
	respBody, status, err := postJSON(agentCfg.Host+"/v1/agent/report", body, map[string]string{"X-Agent-Session": sessionKey})
	if err != nil {
		agentStats.reportSentFail.Add(1)
		slog.Warn("report send failed", "infohash", hexHash, "err", err)
		return
	}
	if status < 200 || status >= 300 {
		agentStats.reportSentFail.Add(1)
		slog.Warn("report rejected", "infohash", hexHash, "status", status, "body", strings.TrimSpace(string(respBody)))
		return
	}
	var resp reportResponse
	if err := json.Unmarshal(respBody, &resp); err != nil {
		agentStats.reportSentFail.Add(1)
		slog.Warn("report decode failed", "infohash", hexHash, "err", err)
		return
	}
	agentStats.reportSentOK.Add(1)
	agentStats.lastReportUnix.Store(time.Now().Unix())
	slog.Info("report accepted", "infohash", hexHash, "fetch_metadata", resp.FetchMetadata)
	if resp.FetchMetadata && fetchQueue != nil {
		select {
		case fetchQueue <- hexHash:
			agentStats.fetchQueued.Add(1)
			slog.Info("fetch queued", "infohash", hexHash)
		default:
			agentStats.fetchQueueFull.Add(1)
			slog.Warn("fetch queue full", "infohash", hexHash)
		}
	}
}

func startFastFetchWorkers(ctx context.Context, client *torrent.Client, sessionKey string, fetchQueue <-chan string, sniffer *snifferManager) {
	const workers = 4
	for i := 0; i < workers; i++ {
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case infohash := <-fetchQueue:
					if infohash == "" {
						continue
					}
					if err := fetchMetadata(ctx, client, sessionKey, "", infohash, nil, sniffer); err != nil {
						slog.Warn("fast metadata fetch failed", "err", err)
					}
				}
			}
		}()
	}
}

func buildMetrics(start time.Time, sniffer *snifferManager, stunMgr *stunManager) map[string]any {
	metrics := map[string]any{}
	server, status, lastErr, retries, lastAttempt, lastSuccess := sniffer.snapshot()
	if server != nil {
		stats := server.Stats()
		metrics["dht_nodes"] = stats.Nodes
	} else {
		metrics["dht_nodes"] = 0
	}
	metrics["sniffer_status"] = status
	if lastErr != "" {
		metrics["sniffer_error"] = lastErr
	}
	if retries > 0 {
		metrics["sniffer_retries"] = retries
	}
	if !lastAttempt.IsZero() {
		metrics["sniffer_last_attempt"] = lastAttempt.Unix()
	}
	if !lastSuccess.IsZero() {
		metrics["sniffer_last_success"] = lastSuccess.Unix()
	}
	metrics["tasks_pending"] = 0
	metrics["uptime_seconds"] = int(time.Since(start).Seconds())
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	metrics["memory_usage"] = mem.Alloc / 1024
	if stunMgr != nil {
		if report := buildNetworkReport(stunMgr); report != nil {
			metrics["network"] = report
		}
	}
	return metrics
}

func buildHostInfo() (json.RawMessage, error) {
	hostname, _ := os.Hostname()
	info := map[string]any{
		"hostname":     hostname,
		"os":           runtime.GOOS,
		"arch":         runtime.GOARCH,
		"cpu_cores":    runtime.NumCPU(),
		"memory_total": 0,
		"version":      "dev",
	}
	data, err := json.Marshal(info)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(data), nil
}

func postJSON(url string, payload []byte, headers map[string]string) ([]byte, int, error) {
	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequest(http.MethodPost, url, body)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	return respBody, resp.StatusCode, nil
}

func installAgent() error {
	if runtime.GOOS != "linux" {
		return errors.New("--install is only supported on Linux")
	}
	if os.Geteuid() != 0 {
		return errors.New("--install requires root")
	}
	if agentCfg.Token == "" || agentCfg.Host == "" {
		return errors.New("--install requires --host and --key")
	}
	if agentCfg.Name == "" {
		hostname, err := os.Hostname()
		if err != nil || hostname == "" {
			agentCfg.Name = "agent"
		} else {
			agentCfg.Name = hostname
		}
	}
	if agentCfg.SystemdUser == "" {
		agentCfg.SystemdUser = "bt-agent"
	}
	if agentCfg.SystemdBinPath == "" {
		agentCfg.SystemdBinPath = "/usr/local/bin/bt-system"
	}
	if agentCfg.SystemdUnitPath == "" {
		agentCfg.SystemdUnitPath = "/etc/systemd/system/bt-agent.service"
	}
	if agentCfg.SystemdCachePath == "" {
		agentCfg.SystemdCachePath = "/tmp/bt-agent-dht.cache"
	}

	if err := ensureUser(agentCfg.SystemdUser); err != nil {
		return err
	}
	if err := copySelf(agentCfg.SystemdBinPath); err != nil {
		return err
	}
	unit := fmt.Sprintf(`[Unit]
Description=BT System Agent
After=network-online.target
Wants=network-online.target

[Service]
User=%s
Group=%s
ExecStart=%s agent --host %s --name %s
Environment="BT_AGENT_REGISTER_KEY=%s"
Restart=always
RestartSec=5s

[Install]
WantedBy=multi-user.target
`, agentCfg.SystemdUser, agentCfg.SystemdUser, agentCfg.SystemdBinPath, agentCfg.Host, agentCfg.Name, agentCfg.Token)
	if err := os.WriteFile(agentCfg.SystemdUnitPath, []byte(unit), 0o644); err != nil {
		return err
	}
	if err := exec.Command("systemctl", "daemon-reload").Run(); err != nil {
		return err
	}
	if err := exec.Command("systemctl", "enable", "--now", "bt-agent").Run(); err != nil {
		return err
	}
	slog.Info("installed systemd service", "unit_path", agentCfg.SystemdUnitPath)
	return nil
}

func ensureUser(name string) error {
	if err := exec.Command("id", name).Run(); err == nil {
		return nil
	}
	return exec.Command("useradd", "--system", "--no-create-home", "--shell", "/usr/sbin/nologin", name).Run()
}

func copySelf(dest string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	src, err := os.Open(exe)
	if err != nil {
		return err
	}
	defer src.Close()
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	defer out.Close()
	if _, err := io.Copy(out, src); err != nil {
		return err
	}
	return os.Chmod(dest, 0o755)
}
