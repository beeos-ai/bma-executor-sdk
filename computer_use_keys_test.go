package bmaexecutor

import (
	"context"
	"errors"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestCuaKeyChord(t *testing.T) {
	for text, want := range map[string][]string{
		"shift+equal": {"shift", "="}, "Shift + Equals": {"shift", "="}, "shift+=": {"shift", "="},
		"+": {"shift", "="}, "plus": {"shift", "="}, "cmd++": {"cmd", "shift", "="}, "shift+plus": {"shift", "="},
		"=": {"="}, "-": {"-"}, "ctrl+\\": {"ctrl", "\\"}, "Page_Down": {"page_down"}, "F12": {"f12"}, "shift": {"shift"},
	} {
		got, err := cuaKeyChord(text, "darwin")
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%q: got %q, %v; want %q", text, got, err, want)
		}
	}
	for _, text := range []string{"", "Shift+notakey", "ctrl+", "ctrl+shift", "a+b", "ctrl+++x", "*", "ctrl+é", "\x00"} {
		if _, err := cuaKeyChord(text, "darwin"); !errors.Is(err, ErrComputerActionRejected) {
			t.Errorf("%q: got %v, want pre-dispatch refusal", text, err)
		}
	}
	// Other drivers keep their own key vocabulary.
	for platform, text := range map[string]string{"linux": "XF86AudioMute", "windows": "NumLock"} {
		got, err := cuaKeyChord(text, platform)
		if err != nil || !slices.Equal(got, []string{strings.ToLower(text)}) {
			t.Errorf("%s: %q, %v", platform, got, err)
		}
	}
}

func TestMacCuaKeyRefusalLeavesSameSessionUsable(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS driver key contract")
	}
	driver, logPath, err := fakeCua(t)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	gate := NewDesktopControlGate(driver, &controlNative{})
	defer gate.Close()
	req := ComputerActionRequest{Action: ComputerActionKey, Text: "shift+notakey", SessionID: "calculator", PID: 7, WindowID: 9}
	if _, err := gate.Action(ctx, req); !errors.Is(err, ErrComputerActionRejected) || errors.Is(err, ErrDesktopRecoveryRequired) {
		t.Fatalf("invalid key: %v", err)
	}
	req.Text = "shift+equal"
	if _, err := gate.Action(ctx, req); err != nil {
		t.Fatalf("valid key: %v", err)
	}
	click := ComputerActionRequest{Action: ComputerActionClick, SessionID: req.SessionID, PID: req.PID, WindowID: req.WindowID, Coordinate: &[2]float64{3, 7}}
	if _, err := gate.Action(ctx, click); err != nil {
		t.Fatalf("next click: %v", err)
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	log := string(raw)
	if strings.Contains(log, "notakey") || strings.Count(log, "hotkey {") != 1 || !strings.Contains(log, `"keys":["shift","="]`) || !strings.Contains(log, "click {") {
		t.Fatalf("unexpected native calls:\n%s", log)
	}

	// The same words from an invoked driver are not a preflight refusal.
	driver.env = append(driver.env, "BMA_TEST_CUA_FAIL_TOOL=hotkey", "BMA_TEST_CUA_FAIL_STDOUT=Unknown key name: equal")
	if _, err := gate.Action(ctx, req); !errors.Is(err, ErrDesktopRecoveryRequired) {
		t.Fatalf("unstructured native error: %v", err)
	}
	if _, err := gate.Action(ctx, click); !errors.Is(err, ErrDesktopRecoveryRequired) {
		t.Fatalf("click after uncertain delivery: %v", err)
	}
}

func TestMacCuaPreflightsEntireKeyBatch(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("macOS driver key contract")
	}
	driver, logPath, err := fakeCua(t)
	if err != nil {
		t.Fatal(err)
	}
	session, _ := computerSession(t, CoreOptions{ComputerUse: driver})
	result := callComputer(t, session, ToolNameComputerAction, map[string]any{
		"action": "batch", "actions": []map[string]any{
			{"action": "click", "coordinate": []int{1, 2}}, {"action": "key", "text": "shift+notakey"},
		},
	})
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError || !strings.Contains(textOf(result), "invalid_arguments") || strings.Contains(string(raw), "click {") || strings.Contains(string(raw), "hotkey {") {
		t.Fatalf("batch = %+v; native calls:\n%s", result, raw)
	}
}
