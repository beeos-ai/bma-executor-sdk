package bmaexecutor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"time"
)

// ComputerActionBrowser uses a typed, page-scoped operation of the same
// computer_action host tool. The host still approves and guards every call.
const ComputerActionBrowser = "browser"

// ComputerBrowserBackend advertises the optional typed browser operations.
// Wrapping hosts implement it only when their policy admits those operations.
type ComputerBrowserBackend interface {
	BrowserAvailable() bool
}

func (d *CuaDriver) BrowserAvailable() bool { return true }

func browserAvailable(backend ComputerUseBackend) bool {
	browser, ok := backend.(ComputerBrowserBackend)
	return ok && browser.BrowserAvailable()
}

// BrowserRequest contains only the page operations the executor supports.
// Driver sessions are assigned by the host, never accepted from model input.
// Prepare creates a driver-owned temporary profile; it cannot attach to the
// user's profile, execute JavaScript or pass arbitrary CDP instructions.
type BrowserRequest struct {
	Method            string  `json:"method"`
	PID               int     `json:"pid,omitempty"`
	WindowID          int     `json:"window_id,omitempty"`
	TargetID          string  `json:"target_id,omitempty"`
	TabID             string  `json:"tab_id,omitempty"`
	Ref               string  `json:"ref,omitempty"`
	URL               string  `json:"url,omitempty"`
	Text              string  `json:"text,omitempty"`
	Label             string  `json:"label,omitempty"`
	Value             string  `json:"value,omitempty"`
	PointerAction     string  `json:"pointer_action,omitempty"`
	DestinationRef    string  `json:"destination_ref,omitempty"`
	Query             string  `json:"query,omitempty"`
	Replace           bool    `json:"replace,omitempty"`
	DeltaX            float64 `json:"delta_x,omitempty"`
	DeltaY            float64 `json:"delta_y,omitempty"`
	IncludeScreenshot bool    `json:"include_screenshot,omitempty"`
}

func (r BrowserRequest) validate() error {
	switch r.Method {
	case "prepare":
		if r.PID != 0 || r.WindowID != 0 || r.TargetID != "" || r.TabID != "" {
			return errors.New("browser prepare creates an isolated temporary profile and takes no existing target")
		}
		return nil
	case "bind":
		if r.PID <= 0 || r.WindowID < 0 || r.TargetID != "" || r.TabID != "" {
			return errors.New("browser bind requires the prepared pid and an optional window_id, with no target_id or tab_id")
		}
		return nil
	case "observe", "navigate", "click", "type", "select", "pointer":
		if r.TargetID == "" || r.TabID == "" || r.PID != 0 || r.WindowID != 0 {
			return errors.New("browser operation requires target_id and tab_id from bind, with no pid or window_id")
		}
	default:
		return fmt.Errorf("unsupported browser method %q", r.Method)
	}
	switch r.Method {
	case "navigate":
		u, err := url.Parse(r.URL)
		if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil {
			return errors.New("browser navigate requires an http or https URL without embedded credentials")
		}
	case "click", "type", "select", "pointer":
		if r.Ref == "" {
			return errors.New("browser action requires a current page ref from observe")
		}
	}
	if r.Method == "select" && ((r.Label == "") == (r.Value == "")) {
		return errors.New("browser select requires exactly one of label or value")
	}
	if r.Method == "pointer" {
		switch r.PointerAction {
		case "hover", "right_click", "double_click", "scroll", "drag":
		default:
			return errors.New("unsupported browser pointer_action")
		}
		if r.PointerAction == "drag" && r.DestinationRef == "" {
			return errors.New("browser drag requires destination_ref")
		}
	}
	return nil
}

// Browser runs a fixed typed operation. The caller must enforce its session's
// admitted browser targets before calling it, just as for native actions.
func (d *CuaDriver) Browser(ctx context.Context, sessionID string, req BrowserRequest) ([]ContentBlock, error) {
	if err := req.validate(); err != nil {
		return nil, err
	}
	args := map[string]any{"session": d.windowSession(sessionID)}
	tool := "browser_" + req.Method
	switch req.Method {
	case "prepare":
		args["allow_launch"] = true
		args["profile"] = map[string]any{"mode": "isolated_new"}
	case "bind":
		tool = "get_browser_state"
		if req.WindowID == 0 {
			windows, err := d.browserWindows(ctx, sessionID, req.PID)
			if err != nil {
				return nil, err
			}
			if len(windows) == 0 {
				return nil, fmt.Errorf("browser_window_pending: prepared browser pid=%d has no native window yet; retry bind with the same pid after waiting, without preparing another browser", req.PID)
			}
			if len(windows) != 1 {
				choices, _ := json.Marshal(windows)
				return nil, fmt.Errorf("browser_window_ambiguous: select one window_id belonging to prepared pid=%d: %s", req.PID, choices)
			}
			req.WindowID = windows[0]["window_id"].(int)
		}
		args["pid"], args["window_id"] = req.PID, req.WindowID
	default:
		args["target_id"], args["tab_id"] = req.TargetID, req.TabID
		switch req.Method {
		case "observe":
			tool = "get_browser_state"
			args["snapshot_format"] = "semantic_v2"
			args["include_screenshot"] = req.IncludeScreenshot
			if req.Query != "" {
				args["query"] = req.Query
			}
		case "navigate":
			args["url"] = req.URL
		case "click", "type", "select", "pointer":
			args["ref"] = req.Ref
			switch req.Method {
			case "type":
				args["text"], args["replace"] = req.Text, req.Replace
			case "select":
				if req.Label != "" {
					args["label"] = req.Label
				} else {
					args["value"] = req.Value
				}
			case "pointer":
				args["action"] = req.PointerAction
				if req.DestinationRef != "" {
					args["destination_ref"] = req.DestinationRef
				}
				if req.PointerAction == "scroll" {
					args["delta_x"], args["delta_y"] = req.DeltaX, req.DeltaY
				}
			}
		}
	}
	var state map[string]any
	var picture ContentBlock
	var err error
	if req.Method == "observe" && req.IncludeScreenshot {
		state, picture, err = d.screenshot(ctx, tool, args)
	} else {
		state, err = d.call(ctx, tool, args, "")
	}
	if err != nil {
		return nil, err
	}
	if req.Method == "prepare" {
		if pid, ok := state["prepared_pid"].(float64); ok && pid > 0 {
			// browser_prepare proves endpoint ownership before the first
			// native window necessarily exists. Expose only this process's
			// windows; the model must never discover them by a desktop shot.
			windows, lookupErr := d.browserWindows(ctx, sessionID, int(pid))
			state["windows"] = windows
			state["next_action"] = map[string]any{"action": ComputerActionBrowser, "browser": map[string]any{"method": "bind", "pid": int(pid)}}
			if lookupErr != nil {
				state["window_lookup_error"] = lookupErr.Error()
			}
			if len(windows) == 0 {
				state["window_status"] = "pending"
				state["hint"] = "Wait and bind this prepared_pid; do not launch another profile or take a desktop screenshot to discover its window."
			}
		}
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	blocks := []ContentBlock{{Type: ContentBlockTypeText, Text: string(raw)}}
	if picture.Data != "" {
		blocks = append(blocks, picture)
	}
	return blocks, nil
}

// browserWindows waits briefly for the prepared process to own a native
// window. It never queries another application's windows or changes focus.
func (d *CuaDriver) browserWindows(ctx context.Context, sessionID string, pid int) ([]map[string]any, error) {
	waitCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	for {
		result, err := d.call(waitCtx, "list_windows", map[string]any{"pid": pid, "session": d.windowSession(sessionID)}, "")
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if waitCtx.Err() != nil {
				return []map[string]any{}, nil
			}
			return nil, err
		}
		visible, hidden := splitWindows(result, pid)
		windows := make([]map[string]any, 0, len(visible)+len(hidden))
		for _, window := range append(visible, hidden...) {
			if window.WindowID > 0 {
				windows = append(windows, map[string]any{"pid": pid, "window_id": window.WindowID, "title": window.Title})
			}
		}
		if len(windows) > 0 {
			return windows, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-waitCtx.Done():
			return windows, nil
		case <-time.After(d.windowWait):
		}
	}
}

// browserInputSchema defines the complete model-facing page operation input.
func browserInputSchema() map[string]any {
	stringField := func(description string) map[string]any {
		return map[string]any{"type": "string", "description": description}
	}
	return map[string]any{"type": "object", "additionalProperties": false, "required": []string{"method"}, "properties": map[string]any{
		"method":             map[string]any{"type": "string", "enum": []string{"prepare", "bind", "observe", "navigate", "click", "type", "select", "pointer"}},
		"pid":                map[string]any{"type": "integer", "minimum": 1, "description": "Browser process from prepare, for bind only."},
		"window_id":          map[string]any{"type": "integer", "minimum": 1, "description": "Optional native window of the prepared browser, for bind only. Omit to select its sole window automatically."},
		"target_id":          stringField("Opaque target returned by bind."),
		"tab_id":             stringField("Opaque task tab returned by bind."),
		"ref":                stringField("Current semantic page ref from observe. Every newer observation or navigation invalidates previous refs."),
		"url":                stringField("http or https URL for navigate."),
		"text":               stringField("Text for type."),
		"replace":            map[string]any{"type": "boolean", "description": "Replace the existing field text."},
		"label":              stringField("Visible option label for select; supply exactly one of label and value."),
		"value":              stringField("Option value for select; supply exactly one of label and value."),
		"pointer_action":     map[string]any{"type": "string", "enum": []string{"hover", "right_click", "double_click", "scroll", "drag"}},
		"destination_ref":    stringField("Current page ref for the drag destination."),
		"delta_x":            map[string]any{"type": "number"},
		"delta_y":            map[string]any{"type": "number"},
		"query":              stringField("Narrow the semantic observation to matching visible text or controls."),
		"include_screenshot": map[string]any{"type": "boolean", "description": "Include this exact tab's viewport when observing. Host authorization governs capture and saving."},
	}}
}

// localComputerAction is computer_action for the backend: with windows or
// without (ComputerWindowsBackend), and without the browser input unless the
// backend offers it.
func localComputerAction(backend ComputerUseBackend) BrainTool {
	base := acpNativeComputerAction
	if windowsAvailable(backend) {
		base = acpComputerAction
	}
	if browserAvailable(backend) {
		return base
	}
	tool := base
	tool.Parameters = make(map[string]any, len(base.Parameters))
	for k, v := range base.Parameters {
		tool.Parameters[k] = v
	}
	source := base.Parameters["properties"].(map[string]any)
	properties := make(map[string]any, len(source))
	for k, v := range source {
		if k != "browser" {
			properties[k] = v
		}
	}
	action := source["action"].(map[string]any)
	properties["action"] = map[string]any{"type": "string", "enum": slices.DeleteFunc(slices.Clone(action["enum"].([]string)),
		func(a string) bool { return a == ComputerActionBrowser })}
	tool.Parameters["properties"] = properties
	tool.Description = "Use the native desktop tools. " + tool.Description[len(browserActionDescription):]
	return tool
}

const browserActionDescription = "For browser tasks, prefer action browser with the typed browser object: prepare launches an isolated temporary Chrome, " +
	"then bind its prepared_pid (window_id is optional when there is one native window), observe its target_id and tab_id, and use only current refs for navigate/click/type/select/pointer. " +
	"The host may append a fresh observation after an action; use those new refs. Never repeat a mutation because capture failed. "
