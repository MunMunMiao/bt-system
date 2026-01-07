package handler

import (
	"bytes"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
)

func TestParseInt64(t *testing.T) {
	if got := parseInt64(""); got != 0 {
		t.Fatalf("expected 0 for empty input, got %d", got)
	}
	if got := parseInt64("not-a-number"); got != 0 {
		t.Fatalf("expected 0 for invalid input, got %d", got)
	}
	if got := parseInt64("42"); got != 42 {
		t.Fatalf("expected 42, got %d", got)
	}
}

func TestReadAll_WithLimit(t *testing.T) {
	data := bytes.Repeat([]byte("a"), 5)
	_, err := readAll(bytes.NewReader(data), 4)
	if err == nil {
		t.Fatal("expected error when payload exceeds limit")
	}
}

func TestReadAll_NoLimit(t *testing.T) {
	data := []byte("hello")
	out, err := readAll(bytes.NewReader(data), 0)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(out, data) {
		t.Fatalf("expected %q, got %q", data, out)
	}
}

func TestReadJSONRaw(t *testing.T) {
	e := echo.New()

	req := httptest.NewRequest("POST", "/", strings.NewReader(`{"a":1}`))
	rec := httptest.NewRecorder()
	ctx := e.NewContext(req, rec)
	raw, err := readJSONRaw(ctx)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(raw) != `{"a":1}` {
		t.Fatalf("unexpected raw body: %s", string(raw))
	}

	req = httptest.NewRequest("POST", "/", strings.NewReader(""))
	rec = httptest.NewRecorder()
	ctx = e.NewContext(req, rec)
	raw, err = readJSONRaw(ctx)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if string(raw) != `{}` {
		t.Fatalf("expected {}, got %s", string(raw))
	}

	req = httptest.NewRequest("POST", "/", strings.NewReader("{"))
	rec = httptest.NewRecorder()
	ctx = e.NewContext(req, rec)
	_, err = readJSONRaw(ctx)
	if err == nil {
		t.Fatal("expected error for invalid json")
	}
}
