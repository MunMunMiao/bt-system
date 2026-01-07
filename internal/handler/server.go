package handler

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"

	"bt-system/internal/config"
	"bt-system/internal/model"
	"bt-system/internal/repository"
	"bt-system/internal/usecase"
)

type Server struct {
	Echo           *echo.Echo
	Repo           *repository.Repository
	Ingest         *usecase.IngestUsecase
	Agent          *usecase.AgentUsecase
	Search         *usecase.SearchUsecase
	MaxUploadBytes int64
}

func NewServer(cfg config.Config, repo *repository.Repository, ingest *usecase.IngestUsecase, agent *usecase.AgentUsecase, search *usecase.SearchUsecase) *Server {
	e := echo.New()
	e.HideBanner = true
	e.Use(middleware.Recover())
	e.Use(middleware.Logger())
	e.Use(middleware.BodyLimit(fmt.Sprintf("%d", cfg.MaxUploadBytes)))

	s := &Server{
		Echo:           e,
		Repo:           repo,
		Ingest:         ingest,
		Agent:          agent,
		Search:         search,
		MaxUploadBytes: cfg.MaxUploadBytes,
	}
	s.registerRoutes()
	return s
}

func (s *Server) registerRoutes() {
	v1 := s.Echo.Group("/v1")
	v1.POST("/search", s.search)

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
	if strings.TrimSpace(req.InfoHash) == "" {
		return c.JSON(http.StatusBadRequest, errorResponse(fmt.Errorf("infohash is required")))
	}
	if _, err := hex.DecodeString(strings.TrimSpace(req.InfoHash)); err != nil {
		return c.JSON(http.StatusBadRequest, errorResponse(fmt.Errorf("invalid infohash")))
	}
	session := c.Request().Header.Get("X-Agent-Session")
	if session == "" {
		session = extractBearer(c.Request().Header.Get("Authorization"))
	}
	fetchMetadata, err := s.Agent.Report(c.Request().Context(), session, strings.TrimSpace(req.InfoHash))
	if err != nil {
		return c.JSON(http.StatusUnauthorized, errorResponse(err))
	}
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
	if strings.TrimSpace(req.InfoHash) == "" || strings.TrimSpace(req.RawFile) == "" {
		return c.JSON(http.StatusBadRequest, errorResponse(fmt.Errorf("infohash and raw_file are required")))
	}
	if _, err := hex.DecodeString(strings.TrimSpace(req.InfoHash)); err != nil {
		return c.JSON(http.StatusBadRequest, errorResponse(fmt.Errorf("invalid infohash")))
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(req.RawFile))
	if err != nil {
		return c.JSON(http.StatusBadRequest, errorResponse(err))
	}
	session := c.Request().Header.Get("X-Agent-Session")
	if session == "" {
		session = extractBearer(c.Request().Header.Get("Authorization"))
	}
	if err := s.Agent.Metadata(c.Request().Context(), session, strings.TrimSpace(req.InfoHash), raw); err != nil {
		return c.JSON(http.StatusBadRequest, errorResponse(err))
	}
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
	return c.JSON(http.StatusOK, map[string]string{"status": "ok"})
}

func buildTorrentResponse(t model.Torrent, similarity *float32) torrentResponse {
	return torrentResponse{
		ID:          t.ID.String(),
		InfoHashHex: hex.EncodeToString(t.InfoHash),
		Name:        t.Name,
		Description: t.Description,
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
