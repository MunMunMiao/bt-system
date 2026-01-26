package handler

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"bt-system/internal/model"
	"bt-system/internal/repository"
	"bt-system/internal/usecase"
	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
)

const defaultMaxUploadBytes int64 = 10 * 1024 * 1024

type Server struct {
	Echo           *echo.Echo
	Repo           *repository.Repository
	Ingest         *usecase.IngestUsecase
	Agent          *usecase.AgentUsecase
	Search         *usecase.SearchUsecase
	MaxUploadBytes int64
}

func NewServer(repo *repository.Repository, ingest *usecase.IngestUsecase, agent *usecase.AgentUsecase, search *usecase.SearchUsecase) *Server {
	e := echo.New()
	e.HideBanner = true
	e.Use(middleware.Recover())
	e.Use(middleware.Logger())
	e.Use(middleware.BodyLimit(fmt.Sprintf("%d", defaultMaxUploadBytes)))

	s := &Server{
		Echo:           e,
		Repo:           repo,
		Ingest:         ingest,
		Agent:          agent,
		Search:         search,
		MaxUploadBytes: defaultMaxUploadBytes,
	}
	s.registerRoutes()
	return s
}

func (s *Server) registerRoutes() {
	v1 := s.Echo.Group("/v1")
	v1.POST("/search", s.search)
	v1.GET("/torrents/:id", s.getTorrent)

	admin := v1.Group("/admin")
	admin.POST("/torrents", s.uploadTorrent)
	admin.POST("/magnets", s.importMagnet)

	agent := v1.Group("/agent")
	agent.POST("/register", s.agentRegister)
	agent.POST("/report", s.agentReport)
	agent.POST("/metadata", s.agentMetadata)
	agent.POST("/heartbeat", s.agentHeartbeat)
	agent.POST("/task/result", s.agentTaskResult)
}

func (s *Server) search(c echo.Context) error {
	if s.Search == nil {
		return c.JSON(http.StatusInternalServerError, errorResponse(errMissingDeps("search")))
	}
	var req searchRequest
	if err := c.Bind(&req); err != nil && err != echo.ErrUnsupportedMediaType && err != io.EOF {
		return c.JSON(http.StatusBadRequest, errorResponse(err))
	}
	items, err := s.Search.Search(c.Request().Context(), req.Query, req.Mode, req.Page, req.PageSize)
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorResponse(err))
	}
	response := make([]torrentResponse, 0, len(items))
	for _, item := range items {
		response = append(response, buildTorrentResponse(item.Torrent, item.Similarity))
	}
	return c.JSON(http.StatusOK, map[string]any{"items": response})
}

func (s *Server) getTorrent(c echo.Context) error {
	if s.Repo == nil {
		return c.JSON(http.StatusInternalServerError, errorResponse(errMissingDeps("repository")))
	}
	rawID := strings.TrimSpace(c.Param("id"))
	if rawID == "" {
		return c.JSON(http.StatusBadRequest, errorResponse(fmt.Errorf("id is required")))
	}
	id, err := uuid.Parse(rawID)
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorResponse(err))
	}
	torrentRow, err := s.Repo.GetTorrent(c.Request().Context(), id)
	if err != nil {
		return c.JSON(http.StatusNotFound, errorResponse(err))
	}
	files, err := s.Repo.ListFiles(c.Request().Context(), id)
	if err != nil {
		return c.JSON(http.StatusInternalServerError, errorResponse(err))
	}
	fileItems := make([]torrentFileItem, 0, len(files))
	for _, f := range files {
		fileItems = append(fileItems, torrentFileItem{Path: f.Path, Size: f.Size})
	}
	resp := torrentDetailResponse{
		ID:          torrentRow.ID.String(),
		InfoHashHex: hex.EncodeToString(torrentRow.InfoHash),
		Name:        torrentRow.Name,
		Description: torrentRow.Description,
		Comment:     torrentRow.Comment,
		TotalSize:   torrentRow.TotalSize,
		FileCount:   torrentRow.FileCount,
		Status:      torrentRow.Status,
		Files:       fileItems,
		CreatedAt:   torrentRow.CreatedAt.Format(time.RFC3339),
		UpdatedAt:   torrentRow.UpdatedAt.Format(time.RFC3339),
	}
	return c.JSON(http.StatusOK, resp)
}

func (s *Server) uploadTorrent(c echo.Context) error {
	if s.Ingest == nil {
		return c.JSON(http.StatusInternalServerError, errorResponse(errMissingDeps("ingest")))
	}
	fileHeader, err := c.FormFile("torrent")
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorResponse(err))
	}
	file, err := fileHeader.Open()
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorResponse(err))
	}
	defer file.Close()
	if fileHeader.Size > s.MaxUploadBytes {
		return c.JSON(http.StatusRequestEntityTooLarge, errorResponse(fmt.Errorf("file too large")))
	}
	data, err := readAll(file, fileHeader.Size)
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorResponse(err))
	}
	metaInput := c.FormValue("meta")
	if metaInput == "" {
		metaInput = c.FormValue("metadata")
	}
	var meta uploadMetaRequest
	if metaInput != "" {
		if err := json.Unmarshal([]byte(metaInput), &meta); err != nil {
			return c.JSON(http.StatusBadRequest, errorResponse(err))
		}
	}
	result, _, err := s.Ingest.Upload(c.Request().Context(), data, usecase.UploadMeta{
		Description: meta.Description,
	})
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorResponse(err))
	}
	return c.JSON(http.StatusOK, buildTorrentResponse(*result, nil))
}

func (s *Server) importMagnet(c echo.Context) error {
	if s.Ingest == nil {
		return c.JSON(http.StatusInternalServerError, errorResponse(errMissingDeps("ingest")))
	}
	var req struct {
		Magnet string `json:"magnet"`
	}
	if err := c.Bind(&req); err != nil {
		return c.JSON(http.StatusBadRequest, errorResponse(err))
	}
	if strings.TrimSpace(req.Magnet) == "" {
		return c.JSON(http.StatusBadRequest, errorResponse(fmt.Errorf("magnet is required")))
	}
	infohash, err := s.Ingest.IngestMagnet(c.Request().Context(), req.Magnet, "admin")
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorResponse(err))
	}
	return c.JSON(http.StatusOK, map[string]any{"infohash": infohash, "status": "queued"})
}

func (s *Server) agentRegister(c echo.Context) error {
	if s.Agent == nil {
		return c.JSON(http.StatusInternalServerError, errorResponse(errMissingDeps("agent")))
	}
	var req usecase.AgentRegisterInput
	if err := c.Bind(&req); err != nil {
		return c.JSON(http.StatusBadRequest, errorResponse(err))
	}
	if req.Token == "" {
		req.Token = extractBearer(c.Request().Header.Get("Authorization"))
	}
	if req.Token == "" {
		req.Token = c.Request().Header.Get("X-Agent-Token")
	}
	result, err := s.Agent.Register(c.Request().Context(), req)
	if err != nil {
		return c.JSON(http.StatusUnauthorized, errorResponse(err))
	}
	slog.Info("agent register", "agent_id", result.Agent.ID.String(), "name", result.Agent.Name, "region", result.Agent.Region)
	return c.JSON(http.StatusOK, map[string]any{
		"agent_id":        result.Agent.ID.String(),
		"session_key":     result.Agent.SessionKey,
		"bootstrap_nodes": result.BootstrapNodes,
		"created_at":      result.Agent.CreatedAt.Format(time.RFC3339),
	})
}

func (s *Server) agentReport(c echo.Context) error {
	if s.Agent == nil {
		return c.JSON(http.StatusInternalServerError, errorResponse(errMissingDeps("agent")))
	}
	var req usecase.AgentReportInput
	if err := c.Bind(&req); err != nil {
		return c.JSON(http.StatusBadRequest, errorResponse(err))
	}
	infohash, err := validateInfohashHex(req.InfoHash)
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorResponse(err))
	}
	session := c.Request().Header.Get("X-Agent-Session")
	if session == "" {
		session = extractBearer(c.Request().Header.Get("Authorization"))
	}
	sessionTag := session
	if len(sessionTag) > 8 {
		sessionTag = sessionTag[:8]
	}
	fetchMetadata, err := s.Agent.Report(c.Request().Context(), session, infohash)
	if err != nil {
		return c.JSON(http.StatusUnauthorized, errorResponse(err))
	}
	slog.Info("agent report", "infohash", infohash, "fetch_metadata", fetchMetadata, "session", sessionTag)
	return c.JSON(http.StatusOK, map[string]any{"fetch_metadata": fetchMetadata})
}

func (s *Server) agentMetadata(c echo.Context) error {
	if s.Agent == nil {
		return c.JSON(http.StatusInternalServerError, errorResponse(errMissingDeps("agent")))
	}
	var req usecase.AgentMetadataInput
	if err := c.Bind(&req); err != nil {
		return c.JSON(http.StatusBadRequest, errorResponse(err))
	}
	if strings.TrimSpace(req.RawFile) == "" {
		return c.JSON(http.StatusBadRequest, errorResponse(fmt.Errorf("raw_file is required")))
	}
	infohash, err := validateInfohashHex(req.InfoHash)
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorResponse(err))
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(req.RawFile))
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorResponse(err))
	}
	session := c.Request().Header.Get("X-Agent-Session")
	if session == "" {
		session = extractBearer(c.Request().Header.Get("Authorization"))
	}
	sessionTag := session
	if len(sessionTag) > 8 {
		sessionTag = sessionTag[:8]
	}
	if err := s.Agent.Metadata(c.Request().Context(), session, infohash, raw); err != nil {
		return c.JSON(http.StatusBadRequest, errorResponse(err))
	}
	slog.Info("agent metadata", "infohash", infohash, "raw_size", len(raw), "session", sessionTag)
	return c.JSON(http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) agentHeartbeat(c echo.Context) error {
	if s.Agent == nil {
		return c.JSON(http.StatusInternalServerError, errorResponse(errMissingDeps("agent")))
	}
	var req usecase.AgentHeartbeatInput
	if err := c.Bind(&req); err != nil && err != echo.ErrUnsupportedMediaType && err != io.EOF {
		return c.JSON(http.StatusBadRequest, errorResponse(err))
	}
	session := c.Request().Header.Get("X-Agent-Session")
	if session == "" {
		session = extractBearer(c.Request().Header.Get("Authorization"))
	}
	tasks, err := s.Agent.Heartbeat(c.Request().Context(), session, req)
	if err != nil {
		return c.JSON(http.StatusUnauthorized, errorResponse(err))
	}
	sessionTag := session
	if len(sessionTag) > 8 {
		sessionTag = sessionTag[:8]
	}
	var dhtNodes any
	var snifferStatus any
	if len(req.Metrics) > 0 && json.Valid(req.Metrics) {
		var metrics map[string]any
		if err := json.Unmarshal(req.Metrics, &metrics); err == nil {
			dhtNodes = metrics["dht_nodes"]
			snifferStatus = metrics["sniffer_status"]
		}
	}
	slog.Info("agent heartbeat", "session", sessionTag, "tasks", len(tasks), "dht_nodes", dhtNodes, "sniffer_status", snifferStatus)
	response := make([]taskResponse, 0, len(tasks))
	for _, task := range tasks {
		response = append(response, taskResponse{
			ID:      task.ID.String(),
			Type:    task.Type,
			Payload: task.Payload,
		})
	}
	return c.JSON(http.StatusOK, map[string]any{"status": "ok", "tasks": response})
}

func (s *Server) agentTaskResult(c echo.Context) error {
	if s.Agent == nil {
		return c.JSON(http.StatusInternalServerError, errorResponse(errMissingDeps("agent")))
	}
	var req usecase.AgentTaskResultInput
	if err := c.Bind(&req); err != nil {
		return c.JSON(http.StatusBadRequest, errorResponse(err))
	}
	taskID, err := uuid.Parse(req.TaskID)
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorResponse(err))
	}
	session := c.Request().Header.Get("X-Agent-Session")
	if session == "" {
		session = extractBearer(c.Request().Header.Get("Authorization"))
	}
	if err := s.Agent.TaskResult(c.Request().Context(), session, taskID, strings.TrimSpace(req.Status), req.ErrorMessage); err != nil {
		return c.JSON(http.StatusBadRequest, errorResponse(err))
	}
	sessionTag := session
	if len(sessionTag) > 8 {
		sessionTag = sessionTag[:8]
	}
	slog.Info("agent task result", "task_id", taskID.String(), "status", strings.TrimSpace(req.Status), "session", sessionTag)
	return c.JSON(http.StatusOK, map[string]string{"status": "ok"})
}

func buildTorrentResponse(t model.Torrent, similarity *float32) torrentResponse {
	return torrentResponse{
		ID:          t.ID.String(),
		InfoHashHex: hex.EncodeToString(t.InfoHash),
		Name:        t.Name,
		Description: t.Description,
		Comment:     t.Comment,
		TotalSize:   t.TotalSize,
		FileCount:   t.FileCount,
		Status:      t.Status,
		Similarity:  similarity,
		CreatedAt:   t.CreatedAt.Format(time.RFC3339),
		UpdatedAt:   t.UpdatedAt.Format(time.RFC3339),
	}
}

func extractBearer(header string) string {
	if header == "" {
		return ""
	}
	parts := strings.SplitN(header, " ", 2)
	if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
		return strings.TrimSpace(parts[1])
	}
	return ""
}
