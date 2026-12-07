package tui

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
	acp "github.com/gfx-labs/go-acp"
)

var tinyPNG = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x02\x00\x00\x00\x90wS\xde\x00\x00\x00\x0cIDATx\x9cc\xf8\xcf\xc0\x00\x00\x03\x01\x01\x00\xc9\xfe\x92\xef\x00\x00\x00\x00IEND\xaeB`\x82")

func TestPastedImagePath(t *testing.T) {
	dir := t.TempDir()
	img := filepath.Join(dir, "my shot.png")
	if err := os.WriteFile(img, tinyPNG, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, in := range []string{img, "file://" + img, "file://" + filepath.Join(dir, "my%20shot.png"), "'" + img + "'", filepath.Join(dir, `my\ shot.png`), "my shot.png"} {
		if got := pastedImagePath(in, dir); got != img {
			t.Errorf("pastedImagePath(%q) = %q, want %q", in, got, img)
		}
	}
	for _, in := range []string{"hello world", img + "\nmore", filepath.Join(dir, "missing.png"), dir} {
		if got := pastedImagePath(in, dir); got != "" {
			t.Errorf("pastedImagePath(%q) = %q, want none", in, got)
		}
	}
}

func TestImageFile(t *testing.T) {
	dir := t.TempDir()
	img := filepath.Join(dir, "a.png")
	txt := filepath.Join(dir, "b.png")
	_ = os.WriteFile(img, tinyPNG, 0o644)
	_ = os.WriteFile(txt, []byte("not an image"), 0o644)
	a, err := imageFile(img)
	if err != nil || a.mime != "image/png" || a.name != "a.png" {
		t.Fatalf("imageFile(png) = %+v, %v", a, err)
	}
	if _, err := imageFile(txt); err == nil {
		t.Fatal("imageFile accepted a text file named .png")
	}
}

// TestFirstTurnAttachmentSurvivesAdoption checks that an image attached before
// the first session exists is both sent in the prompt and still registered in
// u.imgs after adoptSession resets the transcript, so clicking/opening it works.
func TestFirstTurnAttachmentSurvivesAdoption(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	a := &attachAgent{prompts: make(chan acp.PromptRequest, 1)}
	cp, ap := net.Pipe()
	t.Cleanup(func() { _ = cp.Close(); _ = ap.Close() })
	sc := tcell.NewSimulationScreen("")
	if err := sc.Init(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sc.Fini)
	u := &UI{funcs: make(chan func(*UI), 8), connected: true, focused: true, imagesOK: true, ctx: ctx, sc: sc}
	u.conn = acp.NewClientSideConnection(&client{ui: u}, cp, cp, nil)
	go func() { _ = acp.NewAgentSideConnection(a, ap, ap, nil).Serve(ctx) }()
	go func() { _ = u.conn.Serve(ctx) }()

	u.attach(attachment{name: "shot.png", mime: "image/png", data: tinyPNG})
	u.submit("describe this")

	var gotPrompt acp.PromptRequest
	for gotPrompt.SessionId == "" {
		select {
		case gotPrompt = <-a.prompts:
		case f := <-u.funcs:
			f(u)
		case <-ctx.Done():
			t.Fatal("timed out waiting for first prompt")
		}
	}
	if len(gotPrompt.Prompt) != 2 || gotPrompt.Prompt[1].Image == nil {
		t.Fatalf("expected text + image block in first prompt, got %+v", gotPrompt.Prompt)
	}
	if len(u.blocks) == 0 || !strings.Contains(u.blocks[0].text, "🖼 #1") {
		t.Fatalf("expected user block with image marker, got %+v", u.blocks)
	}
	u.openImage(1)
	if !u.rs.panel.open || u.rs.panel.mode != "image" || u.imgs.current() == nil || u.imgs.current().num != 1 {
		t.Fatalf("first-turn image #1 could not be reopened: panel=%+v imgs=%d", u.rs.panel, len(u.imgs.list))
	}
}

type attachAgent struct {
	acp.Agent
	prompts chan acp.PromptRequest
}

func (a *attachAgent) NewSession(context.Context, acp.NewSessionRequest) (acp.NewSessionResponse, error) {
	return acp.NewSessionResponse{SessionId: "s1"}, nil
}

func (a *attachAgent) Prompt(_ context.Context, p acp.PromptRequest) (acp.PromptResponse, error) {
	a.prompts <- p
	return acp.PromptResponse{StopReason: acp.StopReasonEndTurn}, nil
}
