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
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/anacrolix/dht/v2"
	"github.com/anacrolix/torrent"
	"github.com/anacrolix/torrent/bencode"
	"github.com/anacrolix/torrent/metainfo"
	"github.com/denisbrodbeck/machineid"
	"github.com/spf13/cobra"
)

type agentConfig struct {
	Host             string
	Token            string
	Name             string
	Region           string
	DeviceID         string
	DataDir          string
	Heartbeat        time.Duration
	FetchTimeout     time.Duration
	EnableSniff      bool
	Install          bool
	SystemdUser      string
	SystemdDataDir   string
	SystemdBinPath   string
	SystemdUnitPath  string
	SystemdCachePath string
}

var agentCfg agentConfig

var agentCmd = &cobra.Command{
	Use:   "agent",
	Short: "Start the edge agent",
	RunE: func(cmd *cobra.Command, args []string) error {
		if agentCfg.Install {
			return installAgent()
		}
		return runAgent()
	},
}

func init() {
	agentCmd.Flags().StringVar(&agentCfg.Host, "host", "http://localhost:8080", "Core API server base URL")
	agentCmd.Flags().StringVar(&agentCfg.Token, "key", "", "Agent registration token (PSK)")
	agentCmd.Flags().StringVar(&agentCfg.Name, "name", "", "Agent display name")
	agentCmd.Flags().StringVar(&agentCfg.Region, "region", "", "Agent region")
	agentCmd.Flags().StringVar(&agentCfg.DeviceID, "device-id", "", "Override device id (optional)")
	agentCmd.Flags().StringVar(&agentCfg.DataDir, "data-dir", "./data", "Agent data directory")
	agentCmd.Flags().DurationVar(&agentCfg.Heartbeat, "heartbeat", 10*time.Second, "Heartbeat interval")
	agentCmd.Flags().DurationVar(&agentCfg.FetchTimeout, "fetch-timeout", 2*time.Minute, "Metadata fetch timeout")
	agentCmd.Flags().BoolVar(&agentCfg.EnableSniff, "sniff", true, "Enable DHT sniffing")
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
	InfoHash string `json:"infohash"`
}

func runAgent() error {
	if agentCfg.Token == "" {
		agentCfg.Token = os.Getenv("BT_AGENT_REGISTER_KEY")
	}
	if agentCfg.Token == "" {
		agentCfg.Token = os.Getenv("AGENT_REGISTRATION_TOKEN")
	}
	if agentCfg.Token == "" {
		return errors.New("--key is required")
	}
	if agentCfg.Name == "" {
		return errors.New("--name is required")
	}
	if agentCfg.DeviceID == "" {
		deviceID, err := machineid.ID()
		if err != nil {
			return fmt.Errorf("device id: %w", err)
		}
		agentCfg.DeviceID = deviceID
	}
	if agentCfg.DataDir == "" {
		agentCfg.DataDir = "./data"
	}
	if err := os.MkdirAll(agentCfg.DataDir, 0o755); err != nil {
		return err
	}

	hostInfo, err := buildHostInfo()
	if err != nil {
		return err
	}
	registerResp, err := registerAgent(hostInfo)
	if err != nil {
		return err
	}
	fmt.Printf("agent_id=%s\nsession_key=%s\n", registerResp.AgentID, registerResp.SessionKey)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	client, err := torrent.NewClient(nil)
	if err != nil {
		return err
	}
	defer client.Close()

	var fetchQueue chan string
	if agentCfg.EnableSniff {
		fetchQueue = make(chan string, 256)
		startFastFetchWorkers(ctx, client, registerResp.SessionKey, fetchQueue)
	}

	var dhtServer *dht.Server
	if agentCfg.EnableSniff {
		server, err := startSniffer(ctx, registerResp.SessionKey, registerResp.BootstrapNodes, fetchQueue)
		if err != nil {
			fmt.Fprintf(os.Stderr, "dht sniff error: %v\n", err)
		} else {
			dhtServer = server
		}
	}
	if dhtServer != nil {
		defer dhtServer.Close()
	}

	wg := sync.WaitGroup{}
	wg.Add(1)
	go func() {
		defer wg.Done()
		heartbeatLoop(ctx, registerResp.SessionKey, dhtServer, client)
	}()

	<-ctx.Done()
	wg.Wait()
	return nil
}

func registerAgent(hostInfo json.RawMessage) (*registerResponse, error) {
	payload := map[string]any{
		"device_id": agentCfg.DeviceID,
		"name":      agentCfg.Name,
		"token":     agentCfg.Token,
		"region":    agentCfg.Region,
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

func heartbeatLoop(ctx context.Context, sessionKey string, dhtServer *dht.Server, client *torrent.Client) {
	ticker := time.NewTicker(agentCfg.Heartbeat)
	defer ticker.Stop()
	start := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			metrics := buildMetrics(start, dhtServer)
			tasks, err := postHeartbeat(sessionKey, metrics)
			if err != nil {
				fmt.Fprintf(os.Stderr, "heartbeat failed: %v\n", err)
				continue
			}
			for _, task := range tasks {
				handleTask(ctx, sessionKey, client, task)
			}
		}
	}
}

func handleTask(ctx context.Context, sessionKey string, client *torrent.Client, task taskPayload) {
	switch task.Type {
	case "fetch_metadata":
		var payload fetchMetadataPayload
		if err := json.Unmarshal(task.Payload, &payload); err != nil {
			_ = postTaskResult(sessionKey, task.ID, "failed", "invalid payload")
			return
		}
		if err := fetchMetadata(ctx, client, sessionKey, task.ID, payload.InfoHash); err != nil {
			_ = postTaskResult(sessionKey, task.ID, "failed", err.Error())
			return
		}
		_ = postTaskResult(sessionKey, task.ID, "completed", "")
	default:
		_ = postTaskResult(sessionKey, task.ID, "failed", "unsupported task type")
	}
}

func fetchMetadata(ctx context.Context, client *torrent.Client, sessionKey, taskID, infohash string) error {
	if infohash == "" {
		return errors.New("missing infohash")
	}
	magnet := fmt.Sprintf("magnet:?xt=urn:btih:%s", infohash)
	t, err := client.AddMagnet(magnet)
	if err != nil {
		return err
	}
	defer t.Drop()
	select {
	case <-t.GotInfo():
		mi := t.Metainfo()
		buf := &bytes.Buffer{}
		if err := bencode.NewEncoder(buf).Encode(mi); err != nil {
			return err
		}
		payload := map[string]any{
			"infohash": infohash,
			"raw_file": base64.StdEncoding.EncodeToString(buf.Bytes()),
		}
		body, _ := json.Marshal(payload)
		_, status, err := postJSON(agentCfg.Host+"/v1/agent/metadata", body, map[string]string{"X-Agent-Session": sessionKey})
		if err != nil {
			return err
		}
		if status < 200 || status >= 300 {
			return fmt.Errorf("metadata upload failed: status=%d", status)
		}
		return nil
	case <-time.After(agentCfg.FetchTimeout):
		return errors.New("metadata fetch timeout")
	case <-ctx.Done():
		return ctx.Err()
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

func startSniffer(ctx context.Context, sessionKey string, bootstrap []string, fetchQueue chan<- string) (*dht.Server, error) {
	cachePath := agentCfg.SystemdCachePath
	if cachePath == "" {
		cachePath = "/tmp/bt-agent-dht.cache"
	}
	config := dht.NewDefaultServerConfig()
	config.OnAnnouncePeer = func(infoHash metainfo.Hash, ip net.IP, port int, portOk bool) {
		reportInfohash(sessionKey, infoHash, fetchQueue)
	}
	config.StartingNodes = func() ([]dht.Addr, error) {
		var addrs []dht.Addr
		if cached, err := dht.ReadNodesFromFile(cachePath); err == nil {
			for _, node := range cached {
				addrs = append(addrs, dht.NewAddr(node.Addr.UDP()))
			}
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
		return nil, err
	}
	go func() {
		_, _ = server.BootstrapContext(ctx)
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

func reportInfohash(sessionKey string, infoHash metainfo.Hash, fetchQueue chan<- string) {
	hexHash := fmt.Sprintf("%x", infoHash[:])
	reportCache.mu.Lock()
	now := time.Now()
	if el, ok := reportCache.items[hexHash]; ok {
		entry := el.Value.(*reportEntry)
		if now.Sub(entry.at) < reportCache.ttl {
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
	if err != nil || status < 200 || status >= 300 {
		return
	}
	var resp reportResponse
	if err := json.Unmarshal(respBody, &resp); err != nil {
		return
	}
	if resp.FetchMetadata && fetchQueue != nil {
		select {
		case fetchQueue <- hexHash:
		default:
		}
	}
}

func startFastFetchWorkers(ctx context.Context, client *torrent.Client, sessionKey string, fetchQueue <-chan string) {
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
					if err := fetchMetadata(ctx, client, sessionKey, "", infohash); err != nil {
						fmt.Fprintf(os.Stderr, "fast metadata fetch failed: %v\n", err)
					}
				}
			}
		}()
	}
}

func buildMetrics(start time.Time, dhtServer *dht.Server) map[string]any {
	metrics := map[string]any{}
	if dhtServer != nil {
		stats := dhtServer.Stats()
		metrics["dht_nodes"] = stats.Nodes
	} else {
		metrics["dht_nodes"] = 0
	}
	metrics["tasks_pending"] = 0
	metrics["uptime_seconds"] = int(time.Since(start).Seconds())
	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)
	metrics["memory_usage"] = mem.Alloc / 1024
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
	if agentCfg.Token == "" || agentCfg.Name == "" || agentCfg.Host == "" {
		return errors.New("--install requires --host, --key and --name")
	}
	if agentCfg.SystemdUser == "" {
		agentCfg.SystemdUser = "bt-agent"
	}
	if agentCfg.SystemdDataDir == "" {
		agentCfg.SystemdDataDir = "/var/lib/bt-system"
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
	if err := os.MkdirAll(agentCfg.SystemdDataDir, 0o755); err != nil {
		return err
	}
	if err := exec.Command("chown", "-R", fmt.Sprintf("%s:%s", agentCfg.SystemdUser, agentCfg.SystemdUser), agentCfg.SystemdDataDir).Run(); err != nil {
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
ExecStart=%s agent --host %s --name %s --data-dir %s
Environment="BT_AGENT_REGISTER_KEY=%s"
Restart=always
RestartSec=5s

[Install]
WantedBy=multi-user.target
`, agentCfg.SystemdUser, agentCfg.SystemdUser, agentCfg.SystemdBinPath, agentCfg.Host, agentCfg.Name, agentCfg.SystemdDataDir, agentCfg.Token)
	if err := os.WriteFile(agentCfg.SystemdUnitPath, []byte(unit), 0o644); err != nil {
		return err
	}
	if err := exec.Command("systemctl", "daemon-reload").Run(); err != nil {
		return err
	}
	if err := exec.Command("systemctl", "enable", "--now", "bt-agent").Run(); err != nil {
		return err
	}
	fmt.Printf("installed systemd service at %s\n", agentCfg.SystemdUnitPath)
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
