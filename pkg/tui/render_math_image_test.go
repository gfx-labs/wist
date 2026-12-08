package tui

import (
	"bytes"
	"image/png"
	"os/exec"
	"testing"
)

// TestTypesetMath checks LaTeX output becomes a PNG about one cell row per
// line of math, and that bad TeX fails instead of hanging.
func TestTypesetMath(t *testing.T) {
	for _, bin := range []string{"latex", "dvipng"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " is not installed")
		}
	}
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	data, err := typesetMath(`\sum_{j \notin C} A_{ij} \|v_j - v\|_2`, 20, [3]int32{200, 200, 200})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Height < 20 || cfg.Height > 120 {
		t.Errorf("height %d px for one line of math at 20 px cells", cfg.Height)
	}
	if _, err := typesetMath(`\frac{`, 20, [3]int32{200, 200, 200}); err == nil {
		t.Error("broken TeX gave no error")
	}
}
