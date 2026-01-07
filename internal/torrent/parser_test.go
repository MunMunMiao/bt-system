package torrent

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestParse_SingleFile(t *testing.T) {
	// 假设 testdata 在项目根目录，这里需要根据实际运行路径调整
	// 通常运行 go test ./internal/torrent 时，pwd 是 internal/torrent
	// 所以路径是 ../../testdata/sample-single.torrent
	path := filepath.Join("..", "..", "testdata", "sample-single.torrent")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("skipping test: %v", err)
	}

	meta, err := Parse(data)
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}

	if meta.Name == "" {
		t.Error("expected non-empty name")
	}
	if meta.TotalSize <= 0 {
		t.Errorf("expected positive total size, got %d", meta.TotalSize)
	}
	if len(meta.Files) != 1 {
		t.Errorf("expected 1 file, got %d", len(meta.Files))
	}
	if meta.InfoHashHex == "" {
		t.Error("expected infohash hex")
	}
}

func TestParse_MultiFile(t *testing.T) {
	path := filepath.Join("..", "..", "testdata", "sample-multi.torrent")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Skipf("skipping test: %v", err)
	}

	meta, err := Parse(data)
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}

	if len(meta.Files) <= 1 {
		t.Errorf("expected multiple files, got %d", len(meta.Files))
	}
	// 验证文件路径是否包含目录结构 (Multi-file 通常 Name 是目录名，Files[i].Path 是完整相对路径)
	// parser.go 中的逻辑是：path = strings.Join(fi.Path, "/")
	if meta.Files[0].Path == "" {
		t.Error("expected file path")
	}
}

func TestParse_Invalid(t *testing.T) {
	_, err := Parse([]byte("invalid-garbage-data"))
	if err == nil {
		t.Error("expected error for invalid data, got nil")
	}
}

func TestParseMagnet(t *testing.T) {
	// 一个真实的 Ubuntu 磁链示例
	uri := "magnet:?xt=urn:btih:b415c913643e5ff49fe37d304bbb5e6e11ad5101&dn=ubuntu-16.04.1-server-amd64.iso&tr=http%3A%2F%2Ftorrent.ubuntu.com%3A6969%2Fannounce&tr=http%3A%2F%2Fipv6.torrent.ubuntu.com%3A6969%2Fannounce"
	
	m, err := ParseMagnet(uri)
	if err != nil {
		t.Fatalf("ParseMagnet failed: %v", err)
	}
	
	expectedHash := "b415c913643e5ff49fe37d304bbb5e6e11ad5101"
	actualHash := hex.EncodeToString(m.InfoHash[:])
	
	if actualHash != expectedHash {
		t.Errorf("expected hash %s, got %s", expectedHash, actualHash)
	}
	
	if m.DisplayName != "ubuntu-16.04.1-server-amd64.iso" {
		t.Errorf("expected name ubuntu..., got %s", m.DisplayName)
	}
}
