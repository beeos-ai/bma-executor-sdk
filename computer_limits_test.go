package bmaexecutor

import (
	"strings"
	"testing"
)

// TestComputerImageLimits: without image_limits a screenshot fits 1568 px /
// 1.15 MP; with a high-resolution model's limits (2576 px, 4784 visual tokens)
// a 1920x1080 screen is sent as it is, and a larger one fits the visual tokens.
func TestComputerImageLimits(t *testing.T) {
	hires := &ImageLimits{MaxLongEdge: 2576, MaxVisualTokens: 4784}
	for _, c := range []struct {
		name   string
		w, h   int
		limits *ImageLimits
		wantW  int
	}{
		{"default limits scale 1920x1080", 1920, 1080, nil, 1429},
		{"high resolution keeps 1920x1080", 1920, 1080, hires, 1920},
		{"high resolution fits visual tokens", 3024, 1964, hires, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			backend := &screenBackend{w: c.w, h: c.h}
			session, _ := computerSession(t, CoreOptions{ComputerUse: backend})
			result, err := session.CallTool(testContext(t), ToolCallParams{Tool: ToolNameComputerObserve,
				Input: mustJSON(t, map[string]any{}), ImageLimits: c.limits})
			if err != nil {
				t.Fatal(err)
			}
			images := resultImages(t, result)
			if len(images) != 1 {
				t.Fatalf("images = %d", len(images))
			}
			b := images[0].Bounds()
			if c.wantW != 0 && b.Dx() != c.wantW {
				t.Fatalf("width %d, want %d", b.Dx(), c.wantW)
			}
			if c.limits != nil && (max(b.Dx(), b.Dy()) > 2576 || visualTokens(b.Dx(), b.Dy()) > 4784) {
				t.Fatalf("%dx%d exceeds the limits (%d visual tokens)", b.Dx(), b.Dy(), visualTokens(b.Dx(), b.Dy()))
			}
		})
	}
}

// TestComputerActionEndsWithScreenshot: a single action's result ends with a
// screenshot of the screen after it (fitted to the call's image limits); the
// clipboard actions do not take one.
func TestComputerActionEndsWithScreenshot(t *testing.T) {
	backend := &screenBackend{w: 800, h: 600}
	session, _ := computerSession(t, CoreOptions{ComputerUse: backend})
	result := callComputer(t, session, ToolNameComputerAction, map[string]any{"action": "key", "text": "Return"})
	if _, observes := backend.calls(); result.IsError || observes != 1 || len(resultImages(t, result)) != 1 ||
		!strings.Contains(textOf(result), "did key") {
		t.Fatalf("action = %+v, observes %d", result, observes)
	}
	result = callComputer(t, session, ToolNameComputerAction, map[string]any{"action": "clipboard_write", "text": "x"})
	if _, observes := backend.calls(); observes != 1 || len(resultImages(t, result)) != 0 {
		t.Fatalf("clipboard_write = %+v, observes %d", result, observes)
	}
}
