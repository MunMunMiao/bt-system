package handler

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/labstack/echo/v4"
)

type uploadMetaRequest struct {
	Description *string `json:"description"`
}

type searchRequest struct {
	Query    string `json:"query"`
	Mode     string `json:"mode"`
	Page     int    `json:"page"`
	PageSize int    `json:"page_size"`
}

type torrentResponse struct {
	ID          string   `json:"id"`
	InfoHashHex string   `json:"infohash_hex"`
	Name        string   `json:"name"`
	Description *string  `json:"description,omitempty"`
	Comment     *string  `json:"comment,omitempty"`
	TotalSize   int64    `json:"total_size"`
	FileCount   int      `json:"file_count"`
	Status      string   `json:"status"`
	Similarity  *float32 `json:"similarity,omitempty"`
	CreatedAt   string   `json:"created_at"`
	UpdatedAt   string   `json:"updated_at"`
}

type torrentFileItem struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
}

type torrentDetailResponse struct {
	ID          string            `json:"id"`
	InfoHashHex string            `json:"infohash_hex"`
	Name        string            `json:"name"`
	Description *string           `json:"description,omitempty"`
	Comment     *string           `json:"comment,omitempty"`
	TotalSize   int64             `json:"total_size"`
	FileCount   int               `json:"file_count"`
	Status      string            `json:"status"`
	Files       []torrentFileItem `json:"files"`
	CreatedAt   string            `json:"created_at"`
	UpdatedAt   string            `json:"updated_at"`
}

type taskResponse struct {
	ID      string          `json:"id"`
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

func parseInt64(value string) int64 {
	if value == "" {
		return 0
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0
	}
	return parsed
}

func readAll(r io.Reader, maxSize int64) ([]byte, error) {
	if maxSize <= 0 {
		return io.ReadAll(r)
	}
	limit := io.LimitReader(r, maxSize+1)
	data, err := io.ReadAll(limit)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxSize {
		return nil, fmt.Errorf("payload exceeds %d bytes", maxSize)
	}
	return data, nil
}

func readJSONRaw(c echo.Context) (json.RawMessage, error) {
	body, err := io.ReadAll(c.Request().Body)
	if err != nil {
		return nil, err
	}
	if len(body) == 0 {
		return json.RawMessage("{}"), nil
	}
	if !json.Valid(body) {
		return nil, errors.New("invalid json")
	}
	return json.RawMessage(body), nil
}

func errorResponse(err error) map[string]string {
	return map[string]string{"error": err.Error()}
}

func errMissingDeps(name string) error {
	return fmt.Errorf("%s dependencies not configured", name)
}

func validateInfohashHex(raw string) (string, error) {
	value := strings.ToLower(strings.TrimSpace(raw))
	if value == "" {
		return "", errors.New("infohash is required")
	}
	if len(value) != 40 {
		return "", errors.New("invalid infohash")
	}
	if _, err := hex.DecodeString(value); err != nil {
		return "", errors.New("invalid infohash")
	}
	return value, nil
}
