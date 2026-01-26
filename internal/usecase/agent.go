package usecase

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"bt-system/internal/model"
	"bt-system/internal/queue"
	"bt-system/internal/repository"
	"bt-system/internal/torrent"
)

type AgentUsecase struct {
	Repo              *repository.Repository
	Queue             *queue.Queue
	RegistrationToken string
}

type AgentRegisterInput struct {
	DeviceID string          `json:"device_id"`
	Name     string          `json:"name"`
	Token    string          `json:"token"`
	Region   string          `json:"region"`
	HostInfo json.RawMessage `json:"host_info"`
}

type AgentRegisterResult struct {
	Agent          *model.Agent
	BootstrapNodes []string
}

type AgentReportInput struct {
	InfoHash string `json:"infohash"`
}

type AgentMetadataInput struct {
	InfoHash string `json:"infohash"`
	RawFile  string `json:"raw_file"`
}

type AgentHeartbeatInput struct {
	Metrics json.RawMessage `json:"metrics"`
}

type AgentTaskResultInput struct {
	TaskID       string `json:"task_id"`
	Status       string `json:"status"`
	ErrorMessage string `json:"error_message"`
}

func (u *AgentUsecase) Register(ctx context.Context, input AgentRegisterInput) (*AgentRegisterResult, error) {
	if u.Repo == nil {
		return nil, errors.New("agent repository not configured")
	}
	if strings.TrimSpace(u.RegistrationToken) == "" {
		return nil, errors.New("registration token required")
	}
	if input.Token != u.RegistrationToken {
		return nil, errors.New("invalid registration token")
	}
	if strings.TrimSpace(input.DeviceID) == "" {
		return nil, errors.New("device_id is required")
	}
	if strings.TrimSpace(input.Name) == "" {
		return nil, errors.New("name is required")
	}
	if len(input.HostInfo) > 0 && !json.Valid(input.HostInfo) {
		return nil, errors.New("host_info must be valid JSON")
	}
	newSession, err := randomToken(32)
	if err != nil {
		return nil, err
	}
	agent := &model.Agent{
		ID:         uuid.New(),
		DeviceID:   strings.TrimSpace(input.DeviceID),
		Name:       strings.TrimSpace(input.Name),
		Region:     strings.TrimSpace(input.Region),
		HostInfo:   input.HostInfo,
		SessionKey: newSession,
		CreatedAt:  time.Now(),
		UpdatedAt:  time.Now(),
		LastSeenAt: time.Now(),
	}
	stored, err := u.Repo.UpsertAgent(ctx, agent)
	if err != nil {
		return nil, err
	}
	bootstrapNodes, err := u.Repo.ListBootstrapNodes(ctx, true)
	if err != nil {
		return nil, err
	}
	addresses := make([]string, 0, len(bootstrapNodes))
	for _, node := range bootstrapNodes {
		addresses = append(addresses, node.Address)
	}
	return &AgentRegisterResult{Agent: stored, BootstrapNodes: addresses}, nil
}

func (u *AgentUsecase) Report(ctx context.Context, sessionKey string, infohashHex string) (bool, error) {
	if u.Repo == nil {
		return false, errors.New("agent repository not configured")
	}
	if sessionKey == "" {
		return false, errors.New("missing session key")
	}
	infohashHex, infohashBytes, err := normalizeInfohashHex(infohashHex)
	if err != nil {
		return false, err
	}
	agent, err := u.Repo.GetAgentBySession(ctx, sessionKey)
	if err != nil {
		return false, err
	}
	if err := u.Repo.UpdateAgentHeartbeat(ctx, agent.ID); err != nil {
		return false, err
	}
	if u.Queue != nil {
		if err := u.Queue.EnsureStream(ctx); err != nil {
			return false, err
		}
		if err := u.Queue.PublishIngest(ctx, queue.IngestTask{
			Type:        "magnet_ingest",
			InfoHash:    infohashHex,
			Source:      "agent_report",
			RequestedAt: time.Now().UTC().Format(time.RFC3339),
		}); err != nil {
			return false, err
		}
	} else {
		if _, _, err := u.Repo.EnsureTorrentPending(ctx, infohashBytes, infohashHex, nil); err != nil {
			return false, err
		}
		if _, err := u.Repo.EnsureMetadataTask(ctx, infohashHex, nil); err != nil {
			return false, err
		}
	}
	fetchMetadata := true
	if existing, err := u.Repo.GetTorrentByInfohash(ctx, infohashBytes); err == nil {
		if existing.Status == "ready" && len(existing.RawFile) > 0 {
			fetchMetadata = false
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	return fetchMetadata, nil
}

func (u *AgentUsecase) Metadata(ctx context.Context, sessionKey string, infohashHex string, rawFile []byte) error {
	if u.Repo == nil {
		return errors.New("agent repository not configured")
	}
	if sessionKey == "" {
		return errors.New("missing session key")
	}
	infohashHex, _, err := normalizeInfohashHex(infohashHex)
	if err != nil {
		return err
	}
	if len(rawFile) == 0 {
		return errors.New("missing raw_file")
	}
	agent, err := u.Repo.GetAgentBySession(ctx, sessionKey)
	if err != nil {
		return err
	}
	if err := u.Repo.UpdateAgentHeartbeat(ctx, agent.ID); err != nil {
		return err
	}
	parsed, err := torrent.Parse(rawFile)
	if err != nil {
		return err
	}
	if parsed.InfoHashHex != infohashHex {
		return errors.New("infohash mismatch")
	}
	updated, err := u.Repo.UpdateTorrentRawFileByInfohash(ctx, parsed.InfoHash[:], rawFile)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			created, _, createErr := u.Repo.EnsureTorrentPending(ctx, parsed.InfoHash[:], parsed.Name, nil)
			if createErr != nil {
				return createErr
			}
			updated = created
			if err := u.Repo.UpdateTorrentRawFile(ctx, updated.ID, rawFile); err != nil {
				return err
			}
		} else {
			return err
		}
	}
	if err := ApplyTorrentMetadata(ctx, u.Repo, u.Queue, updated.ID, rawFile); err != nil {
		return err
	}
	return nil
}

func (u *AgentUsecase) Heartbeat(ctx context.Context, sessionKey string, _ AgentHeartbeatInput) ([]model.AgentTask, error) {
	if u.Repo == nil {
		return nil, errors.New("agent repository not configured")
	}
	if sessionKey == "" {
		return nil, errors.New("missing session key")
	}
	agent, err := u.Repo.GetAgentBySession(ctx, sessionKey)
	if err != nil {
		return nil, err
	}
	if err := u.Repo.UpdateAgentHeartbeat(ctx, agent.ID); err != nil {
		return nil, err
	}
	tasks, err := u.Repo.ClaimPendingTasks(ctx, agent.ID, 10)
	if err != nil {
		return nil, err
	}
	return tasks, nil
}

func (u *AgentUsecase) TaskResult(ctx context.Context, sessionKey string, taskID uuid.UUID, status string, errMsg string) error {
	if u.Repo == nil {
		return errors.New("agent repository not configured")
	}
	if sessionKey == "" {
		return errors.New("missing session key")
	}
	if taskID == uuid.Nil {
		return errors.New("missing task_id")
	}
	agent, err := u.Repo.GetAgentBySession(ctx, sessionKey)
	if err != nil {
		return err
	}
	status = strings.ToLower(strings.TrimSpace(status))
	switch status {
	case "completed":
		err := u.Repo.CompleteAgentTaskForAgent(ctx, agent.ID, taskID)
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("task not assigned to agent")
		}
		return err
	case "failed":
		err := u.Repo.FailAgentTaskForAgent(ctx, agent.ID, taskID, strings.TrimSpace(errMsg))
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("task not assigned to agent")
		}
		return err
	default:
		return errors.New("invalid status")
	}
}

func normalizeInfohashHex(infohashHex string) (string, []byte, error) {
	infohashHex = strings.ToLower(strings.TrimSpace(infohashHex))
	if infohashHex == "" {
		return "", nil, errors.New("missing infohash")
	}
	if len(infohashHex) != 40 {
		return "", nil, errors.New("invalid infohash")
	}
	bytes, err := hex.DecodeString(infohashHex)
	if err != nil {
		return "", nil, errors.New("invalid infohash")
	}
	return infohashHex, bytes, nil
}

func randomToken(n int) (string, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}
