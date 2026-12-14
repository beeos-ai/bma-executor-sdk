package bmaexecutor

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

type windowExportBackend struct {
	screenBackend
	blocks     []ContentBlock
	captureErr error
}

func (b *windowExportBackend) ComputerWindows() bool      { return true }
func (b *windowExportBackend) ComputerWindowExport() bool { return true }
func (b *windowExportBackend) Action(ctx context.Context, req ComputerActionRequest) ([]ContentBlock, error) {
	_, err := b.screenBackend.Action(ctx, req)
	if b.captureErr != nil {
		return nil, b.captureErr
	}
	return b.blocks, err
}

type windowExportConfirm struct {
	*windowExportBackend
	confirmed atomic.Int32
}

func (b *windowExportConfirm) ConfirmWindowExport(_ context.Context, req ComputerActionRequest, name string) error {
	b.confirmed.Add(1)
	if req.ToolCallID == "" || req.SessionID != "sess_export" || req.PID != 18 || req.WindowID != 42 || req.OutputName != name || name != "calc.png" {
		return errors.New("approval_denied")
	}
	return nil
}

type windowExportRig struct {
	core    *Core
	files   *SessionFiles
	client  *Client
	session *Session
	gate    *DesktopControlGate
	daemon  *fakeDaemonFiles
	backend *windowExportBackend
	confirm *windowExportConfirm
}

func newWindowExportRig(t *testing.T, confirmation bool) *windowExportRig {
	t.Helper()
	r := &windowExportRig{
		backend: &windowExportBackend{screenBackend: screenBackend{w: 50, h: 20}},
		daemon:  &fakeDaemonFiles{processes: map[string]string{"prc_a": "sess_export", "prc_b": "sess_other"}},
	}
	source := &screenBackend{w: 63, h: 28}
	blocks, err := source.Observe(t.Context(), ComputerObserveRequest{})
	if err != nil {
		t.Fatal(err)
	}
	r.backend.blocks = blocks[:1]
	var host ComputerUseBackend = r.backend
	if confirmation {
		r.confirm = &windowExportConfirm{windowExportBackend: r.backend}
		host = r.confirm
	}
	r.gate = NewDesktopControlGate(host, nil)
	t.Cleanup(r.gate.Close)
	core := newTestCore(t, CoreOptions{ComputerUse: r.gate})
	r.core = core
	if core.Capabilities().ComputerWindowExport {
		t.Fatal("export without SessionFiles")
	}
	r.files, err = NewSessionFiles(SessionFilesOptions{Root: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := core.Register(NewProcessCapability(core, ProcessOptions{SessionFiles: r.files})); err != nil {
		t.Fatal(err)
	}
	if !core.Capabilities().ComputerWindowExport {
		t.Fatal("gate lost export capability")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.HasSuffix(req.URL.Query().Get("path"), "/bad.png") {
			_, _ = fmt.Fprintf(w, `{"file_id":"file_out","digest":"sha256:incorrect","size_bytes":%d}`, req.ContentLength)
			return
		}
		r.daemon.ServeHTTP(w, req)
	}))
	t.Cleanup(srv.Close)
	b, client := attachInProcess(t, core, "cloud", func(o *Options) { o.BaseURL, o.EnvironmentKey = srv.URL, "mtok" })
	r.client = client
	r.session = readySession(t, b, SessionAssignParams{SessionID: "sess_export", Metadata: map[string]string{MetadataAgentSessionID: "sess_export"}, Lease: Lease{Token: "lease"}})
	return r
}

func (r *windowExportRig) syncAndObserve(t *testing.T) {
	t.Helper()
	if err := r.files.syncSession(t.Context(), r.client, r.session.ID(), "prc_a"); err != nil {
		t.Fatal(err)
	}
	if res := callComputer(t, r.session, ToolNameComputerObserve, map[string]any{"pid": 18, "window_id": 42}); res.IsError {
		t.Fatal(textOf(res))
	}
}

func (r *windowExportRig) export(t *testing.T, name, mode string) ToolResultParams {
	t.Helper()
	var permission *ToolPermission
	if mode != "" {
		permission = &ToolPermission{Mode: mode}
	}
	res, err := r.session.CallTool(testContext(t), ToolCallParams{Tool: ToolNameComputerAction, Permission: permission, Input: mustJSON(t, map[string]any{
		"action": ComputerActionExportWindowPNG, "output_name": name, "pid": 18, "window_id": 42,
	})})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestComputerWindowExportVerifiedReceipt(t *testing.T) {
	r := newWindowExportRig(t, false)
	r.syncAndObserve(t)
	res := r.export(t, "calc.png", PermissionModeAlwaysAsk)
	out := r.daemon.uploaded()
	raw, _ := base64.StdEncoding.DecodeString(r.backend.blocks[0].Data)
	if res.IsError || len(res.Content) != 1 || res.Content[0].Type != ContentBlockTypeText || res.Content[0].Data != "" || len(out) != 1 {
		t.Fatalf("receipt=%s uploads=%d", textOf(res), len(out))
	}
	if got := out[0]; got.sessionID != "sess_export" || got.path == "" || !strings.HasSuffix(got.path, "/calc.png") || got.content != string(raw) {
		t.Fatal("wrong destination or PNG bytes")
	}
	line, guidance, ok := strings.Cut(res.Content[0].Text, "\n")
	wantLine := fmt.Sprintf("Window PNG uploaded. filename=calc.png path=%s file_id=file_out size_bytes=%d digest=%s", out[0].path, len(raw), digestOf(raw))
	if line != wantLine || !ok {
		t.Fatalf("expected the original receipt line followed by guidance, got %q", res.Content[0].Text)
	}
	for _, want := range []string{"Direct upload verified", "remote session path only", "Do not check local directories", "shell", "upload it again", "Mention calc.png in your final reply"} {
		if !strings.Contains(guidance, want) {
			t.Errorf("guidance missing %q", want)
		}
	}
	if strings.Contains(textOf(res), r.backend.blocks[0].Data) {
		t.Fatal("PNG leaked to model")
	}
	actions, observed := r.backend.calls()
	if len(actions) != 1 || observed != 1 || actions[0].Frame == nil || actions[0].Frame.Width != 50 || actions[0].OutputName != "calc.png" {
		t.Fatalf("actions=%v observations=%d", actions, observed)
	}
	_, outputs := r.files.Dirs(r.session.ID())
	if entries, err := os.ReadDir(outputs); err != nil || len(entries) != 0 {
		t.Fatal("staged screenshot on disk")
	}
	if again := r.export(t, "Calc.png", PermissionModeAlwaysAsk); !again.IsError || !strings.Contains(textOf(again), "output_exists") {
		t.Fatal(textOf(again))
	}
	if again := r.export(t, "bad.png", PermissionModeAlwaysAsk); !again.IsError || !strings.Contains(textOf(again), "output_upload_failed") || strings.Contains(textOf(again), "Direct upload verified") {
		t.Fatal(textOf(again))
	}
}

func TestComputerWindowExportRequiresSyncableFiles(t *testing.T) {
	handler := func(context.Context, ToolCallParams, func(string)) (ToolResultParams, error) {
		return ToolResultParams{}, nil
	}
	client := &Client{toolHandlers: map[string]toolHandler{ToolNameComputerObserve: handler, ToolNameComputerAction: handler}}
	for _, tc := range []struct {
		files *SessionFilesCapability
		want  bool
	}{
		{nil, false}, {&SessionFilesCapability{Memory: true}, false},
		{&SessionFilesCapability{Root: t.TempDir()}, false},
		{&SessionFilesCapability{Root: t.TempDir(), Memory: true}, true},
	} {
		client.options.Capabilities = Capabilities{ComputerUse: true, ComputerWindows: true, ComputerWindowExport: true, SessionFiles: tc.files}
		if got := client.registeredCapabilities().ComputerWindowExport; got != tc.want {
			t.Errorf("files=%+v: advertised=%t", tc.files, got)
		}
	}
}

func TestComputerWindowExportChecksBeforeCapture(t *testing.T) {
	r := newWindowExportRig(t, false)
	expect := func(name, mode, code string) {
		t.Helper()
		if res := r.export(t, name, mode); !res.IsError || !strings.Contains(textOf(res), code) {
			t.Fatalf("want %s got %s", code, textOf(res))
		}
	}
	expect("calc.png", "", "session_files_unavailable")
	if err := r.files.prepare(t.Context(), r.client, r.session.ID(), "prc_b"); err == nil {
		t.Fatal("foreign manifest accepted")
	}
	expect("calc.png", "", "session_files_unavailable")
	if err := r.files.prepare(t.Context(), r.client, r.session.ID(), "prc_a"); err != nil {
		t.Fatal(err)
	}
	callComputer(t, r.session, ToolNameComputerObserve, map[string]any{"pid": 18, "window_id": 41})
	expect("calc.png", PermissionModeAlwaysAsk, ComputerErrorWindowFrameRequired)
	r.syncAndObserve(t)
	expect("calc.png", "", "approval_required")
	expect("calc.png", PermissionModeAlwaysAllow, "approval_required")
	for _, name := range []string{"", "a.jpg", ".png", "../calc.png", "x/a.png", "a\\b.png", "test.png.png", "a.PNG", strings.Repeat("x", 121) + ".png"} {
		expect(name, PermissionModeAlwaysAsk, "output_name")
	}
	_, outputs := r.files.Dirs(r.session.ID())
	if err := os.WriteFile(filepath.Join(outputs, "existing.png"), []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	expect("existing.png", PermissionModeAlwaysAsk, "output_exists")
	batch := callComputer(t, r.session, ToolNameComputerAction, map[string]any{"action": "batch", "actions": []any{
		map[string]any{"action": "key", "text": "Return"},
		map[string]any{"action": "export_window_png", "pid": 18, "window_id": 42, "output_name": "calc.png"},
	}})
	if !batch.IsError || !strings.Contains(textOf(batch), "outside batches") {
		t.Fatal(textOf(batch))
	}
	r.gate.Close()
	expect("calc.png", PermissionModeAlwaysAsk, ErrDesktopObservation.Error())
	if calls, _ := r.backend.calls(); len(calls) > 0 || len(r.daemon.uploaded()) != 0 {
		t.Fatal("refused export reached host")
	}
}

func TestComputerWindowExportHostApproval(t *testing.T) {
	r := newWindowExportRig(t, true)
	r.syncAndObserve(t)
	if res := r.export(t, "other.png", ""); !res.IsError || !strings.Contains(textOf(res), "approval_denied") {
		t.Fatal(textOf(res))
	}
	if res := r.export(t, "calc.png", ""); res.IsError || r.confirm.confirmed.Load() != 2 {
		t.Fatal(textOf(res))
	}
	if calls, _ := r.backend.calls(); len(calls) != 1 || len(r.daemon.uploaded()) != 1 {
		t.Fatal("unexpected capture count")
	}
}

func TestComputerWindowExportImageAndSchema(t *testing.T) {
	r := newWindowExportRig(t, false)
	block := r.backend.blocks[0]
	raw, _ := base64.StdEncoding.DecodeString(block.Data)
	for _, input := range [][]ContentBlock{
		nil, {block, block}, {{Type: ContentBlockTypeText, Data: block.Data}},
		{{Type: ContentBlockTypeImage, MimeType: "image/png", Data: "bad"}},
		{{Type: ContentBlockTypeImage, MimeType: "image/png", Data: base64.StdEncoding.EncodeToString(raw[:len(raw)-1])}},
		{{Type: ContentBlockTypeImage, MimeType: "image/png", Data: base64.StdEncoding.EncodeToString(append(raw, 1))}},
	} {
		if _, err := windowPNG(input, 1<<20); err == nil {
			t.Error("accepted bad PNG")
		}
	}
	if _, err := windowPNG([]ContentBlock{block}, 1); err == nil {
		t.Error("size limit ignored")
	}
	for _, export := range []bool{false, true} {
		tool := localComputerAction(r.gate, false, export)
		props := tool.Parameters["properties"].(map[string]any)
		enum := props["action"].(map[string]any)["enum"].([]string)
		if slices.Contains(enum, ComputerActionExportWindowPNG) != export || (props["output_name"] != nil) != export {
			t.Fatal("export schema mismatch")
		}
	}
}

func TestComputerWindowExportConcurrentSameName(t *testing.T) {
	r := newWindowExportRig(t, false)
	r.syncAndObserve(t)
	params := ToolCallParams{
		Tool: ToolNameComputerAction, Permission: &ToolPermission{Mode: PermissionModeAlwaysAsk},
		Input: mustJSON(t, map[string]any{"action": ComputerActionExportWindowPNG, "pid": 18, "window_id": 42, "output_name": "same.png"}),
	}
	results := make(chan ToolResultParams, 2)
	ctx := testContext(t)
	for range 2 {
		go func() {
			res, err := r.session.CallTool(ctx, params)
			if err != nil {
				t.Error(err)
			}
			results <- res
		}()
	}
	first, second := <-results, <-results
	if first.IsError == second.IsError || !strings.Contains(textOf(first)+textOf(second), "output_exists") {
		t.Fatalf("unexpected concurrent results %q %q", textOf(first), textOf(second))
	}
	if calls, _ := r.backend.calls(); len(calls) != 1 || len(r.daemon.uploaded()) != 1 {
		t.Fatal("duplicate capture or upload")
	}
}

func TestComputerWindowExportCaptureFailureKeepsGateUsable(t *testing.T) {
	backend := &windowExportBackend{captureErr: errors.New("window closed")}
	gate := NewDesktopControlGate(backend, nil)
	defer gate.Close()
	req := ComputerActionRequest{SessionID: "session", Action: ComputerActionExportWindowPNG, PID: 18, WindowID: 42}
	if _, err := gate.Action(t.Context(), req); !errors.Is(err, backend.captureErr) {
		t.Fatal(err)
	}
	backend.captureErr = nil
	if _, err := gate.Action(t.Context(), req); err != nil {
		t.Fatalf("failed read-only capture blocked desktop control: %v", err)
	}
}

func TestComputerWindowExportRechecksSession(t *testing.T) {
	r := newWindowExportRig(t, true)
	r.syncAndObserve(t)
	s := r.files.session(r.session.ID())
	s.mu.Lock()
	s.anchorExpired = true
	s.mu.Unlock()
	if res := r.export(t, "calc.png", ""); !res.IsError || !strings.Contains(textOf(res), "session_files_unavailable") {
		t.Fatal(textOf(res))
	}
	if r.confirm.confirmed.Load() != 0 {
		t.Fatal("asked to approve an expired file session")
	}
	r.syncAndObserve(t)
	r.daemon.update(func() { r.daemon.failUploads = 1 })
	if res := r.export(t, "calc.png", ""); !res.IsError || !strings.Contains(textOf(res), "output_upload_failed") {
		t.Fatal(textOf(res))
	}
	if res := r.export(t, "calc.png", ""); res.IsError || r.confirm.confirmed.Load() != 2 {
		t.Fatal("failed upload reused approval or kept name reserved")
	}
}
