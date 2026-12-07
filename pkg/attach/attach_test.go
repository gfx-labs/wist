package attach

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

var tinyPNG = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00\x90wS\xde\x00\x00\x00\x0cIDATx\x9cc\xf8\xcf\xc0\x00\x00\x03\x01\x01\x00\xc9\xfe\x92\xef\x00\x00\x00\x00IEND\xaeB`\x82")

func TestFileValidation(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "ok.png")
	if err := os.WriteFile(good, tinyPNG, 0o600); err != nil {
		t.Fatal(err)
	}
	im, err := File(good)
	if err != nil || im.Mime != "image/png" || im.Name != "ok.png" {
		t.Fatalf("valid png: %+v %v", im, err)
	}
	if _, err := File(dir); err == nil {
		t.Fatal("directory accepted")
	}
	bad := filepath.Join(dir, "bad.png")
	if err := os.WriteFile(bad, []byte("plain text"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := File(bad); err == nil {
		t.Fatal("non-image accepted")
	}
	// Named pipe (FIFO) must be rejected without blocking on ReadAll.
	fifo := filepath.Join(dir, "pipe.png")
	if err := syscall.Mkfifo(fifo, 0o600); err == nil {
		if _, err := File(fifo); err == nil {
			t.Fatal("FIFO accepted")
		}
	}
}
