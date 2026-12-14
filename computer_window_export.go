package bmaexecutor

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// ComputerWindowExportBackend opts a window-aware backend into export_window_png.
// Action returns exactly one image/png block for Core to upload. The model
// receives the server's file receipt only.
type ComputerWindowExportBackend interface {
	ComputerWindowExport() bool
}

// ComputerWindowExportConfirmer asks the user once for this exact export when
// an older harness omits the permission. A missing confirmer refuses the call.
type ComputerWindowExportConfirmer interface {
	ConfirmWindowExport(ctx context.Context, req ComputerActionRequest, outputName string) error
}

func windowExportAvailable(backend ComputerUseBackend) bool {
	host, ok := backend.(ComputerWindowExportBackend)
	return ok && windowsAvailable(backend) && host.ComputerWindowExport()
}

func supportsWindowExport(c Capabilities) bool {
	return c.ComputerUse && c.ComputerWindows && c.SessionFiles != nil &&
		strings.TrimSpace(c.SessionFiles.Root) != "" && c.SessionFiles.Memory
}

func confirmWindowExport(ctx context.Context, backend ComputerUseBackend, req ComputerActionRequest, outputName string) error {
	host, ok := backend.(ComputerWindowExportConfirmer)
	if !ok {
		return errors.New("approval_required: approve this window export first")
	}
	return host.ConfirmWindowExport(ctx, req, outputName)
}

// A general allow for computer_action never approves a file export. Match
// encoding/json's case-insensitive field names even for noncanonical inputs.
func windowExportPolicy(permission, tool string, input map[string]any) string {
	if tool == ToolNameComputerAction && permission != "deny" {
		for name, value := range input {
			if !strings.EqualFold(name, "action") {
				continue
			}
			// Local Go callers can supply a named string or json.RawMessage.
			// Use the same representation as the tool dispatch.
			action, ok := value.(string)
			if !ok {
				raw, err := json.Marshal(value)
				if err != nil || json.Unmarshal(raw, &action) != nil {
					return "ask"
				}
			}
			if action == ComputerActionExportWindowPNG {
				return "ask"
			}
		}
	}
	return permission
}

var windowOutputName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,119}\.png$`)

var errWindowSession = &computerRefusal{"session_files_unavailable", "Sync the current session's files before exporting a window."}

// Look up an already synced session. SessionFiles.session would instead
// allocate an empty entry, which has no verified upload authority.
func (c *Core) windowExportSession(key coreKey, req ComputerActionRequest) (*fileSession, error) {
	if !windowExportAvailable(c.opts.ComputerUse) {
		return nil, &computerRefusal{"capability_unavailable", "This computer cannot export window PNGs."}
	}
	files := c.files.Load()
	if files == nil || !sessionIDPattern.MatchString(key.session) {
		return nil, errWindowSession
	}
	caller := c.session(key)
	if caller == nil || caller.client != nil && sessionProcessContext(caller).AgentSessionID != key.session {
		return nil, errWindowSession
	}
	files.mu.Lock()
	s := files.sessions[key.session]
	files.mu.Unlock()
	if s == nil {
		return nil, errWindowSession
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.windowOutputReady(caller) {
		return nil, errWindowSession
	}
	if req.Frame == nil || req.Frame.PID != req.PID || req.Frame.WindowID != req.WindowID || req.Frame.Width <= 0 || req.Frame.Height <= 0 {
		return nil, &computerRefusal{ComputerErrorWindowFrameRequired, "Observe the requested window before exporting it."}
	}
	if _, err := os.Lstat(filepath.Join(s.outputs, req.OutputName)); !errors.Is(err, os.ErrNotExist) || s.windowExports[strings.ToLower(req.OutputName)] {
		return nil, &computerRefusal{"output_exists", "Choose a new PNG filename for this session."}
	}
	return s, nil
}

func (s *fileSession) windowOutputReady(caller *CoreSession) bool {
	return s.outputsReady && s.client != nil && (caller.client == nil || caller.client == s.client) &&
		s.anchor != "" && !s.anchorExpired && time.Since(s.lastActive) < sessionFilesIdle
}

func (c *Core) exportWindowPNG(ctx context.Context, key coreKey, req ComputerActionRequest, permission *ToolPermission) ([]ContentBlock, error) {
	if req.ToolCallID == "" {
		return nil, errors.New("approval_required: missing window export call ID")
	}
	// The local route forwards only an approval matching the dispatched
	// bytes. A legacy remote harness may defer to a host confirmation.
	caller := c.session(key)
	if caller == nil {
		return nil, errWindowSession
	}
	switch {
	case caller.client != nil && permission == nil:
		if err := confirmWindowExport(ctx, c.opts.ComputerUse, req, req.OutputName); err != nil {
			return nil, err
		}
	case permission == nil || permission.Mode != PermissionModeAlwaysAsk:
		return nil, errors.New("approval_required: approve this window export first")
	}
	// A confirmation can outlive the assigned session. Recheck it before
	// capture and reserve the basename across concurrent tool calls.
	s, err := c.windowExportSession(key, req)
	if err != nil {
		return nil, err
	}
	name := strings.ToLower(req.OutputName)
	s.mu.Lock()
	if s.windowExports[name] {
		s.mu.Unlock()
		return nil, errors.New("output_exists: choose a new PNG filename for this session")
	}
	if s.windowExports == nil {
		s.windowExports = make(map[string]bool)
	}
	s.windowExports[name] = true
	s.mu.Unlock()
	done := false
	defer func() {
		if !done {
			s.mu.Lock()
			delete(s.windowExports, name)
			s.mu.Unlock()
		}
	}()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	blocks, err := c.computerAction(ctx, req)
	if err != nil {
		return nil, err
	}
	files := c.files.Load()
	data, err := windowPNG(blocks, files.maxOutputBytes)
	if err != nil {
		return nil, err
	}
	files.mu.Lock()
	active := files.sessions[key.session] == s
	files.mu.Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !active || !s.windowOutputReady(caller) {
		return nil, errWindowSession
	}
	// The daemon versions repeated paths. Give this output a unique path
	// while preserving the user-visible filename. Never stage it on disk.
	path := "window-exports/" + rand.Text() + "/" + req.OutputName
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(data))
	result, err := s.postOutput(ctx, path, digest, bytes.NewReader(data), int64(len(data)))
	if err != nil || result.FileID == "" || result.SizeBytes != int64(len(data)) {
		return nil, errors.New("output_upload_failed: the session output receipt could not be verified")
	}
	done = true
	receipt := fmt.Sprintf("Window PNG uploaded. filename=%s path=%s file_id=%s size_bytes=%d digest=%s",
		req.OutputName, path, result.FileID, result.SizeBytes, digest)
	guidance := "Direct upload verified. This is a remote session path only. " +
		"Do not check local directories, run shell checks or upload it again. Mention " + req.OutputName + " in your final reply."
	return []ContentBlock{{Type: ContentBlockTypeText, Text: receipt + "\n" + guidance}}, nil
}

func windowPNG(blocks []ContentBlock, limit int64) ([]byte, error) {
	invalid := errors.New("invalid_window_png: expected one valid window PNG within the upload limit")
	if len(blocks) != 1 || blocks[0].Type != ContentBlockTypeImage || blocks[0].MimeType != "image/png" || len(blocks[0].Data) > 24*1024*1024 {
		return nil, invalid
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(blocks[0].Data)
	if err != nil || int64(len(raw)) > limit {
		return nil, invalid
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width > 16384 || cfg.Height > 16384 || int64(cfg.Width)*int64(cfg.Height) > 64*1024*1024 {
		return nil, invalid
	}
	reader := bytes.NewReader(raw)
	if _, err := png.Decode(reader); err != nil || reader.Len() != 0 {
		return nil, invalid
	}
	return raw, nil
}
