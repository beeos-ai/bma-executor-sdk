package bmaexecutor

import (
	"context"
	"runtime"
	"slices"
	"strings"
)

// ValidateCuaAction checks Cua Driver input without connecting to the daemon.
// Wrapping hosts can call it during preflight, before approval or any earlier
// step of a batch runs. Keyboard names are specific to the driver platform.
func ValidateCuaAction(req ComputerActionRequest) error {
	if req.Action != ComputerActionKey {
		return nil
	}
	_, err := cuaKeyChord(req.Text, runtime.GOOS)
	return err
}

func (d *CuaDriver) PreflightAction(_ context.Context, req ComputerActionRequest) error {
	return ValidateCuaAction(req)
}

func (d *CuaDriver) PreflightObserve(context.Context, ComputerObserveRequest) error {
	return nil
}

// cuaKeyChord runs both at preflight and on direct Action calls. An invalid
// macOS key must be refused here: the native driver may move focus before it
// discovers the unknown key and reports an unstructured input error.
func cuaKeyChord(text, platform string) ([]string, error) {
	text = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(text), " ", ""))
	if platform != "darwin" {
		return strings.Split(text, "+"), nil
	}
	if text == "+" || strings.HasSuffix(text, "++") {
		text = strings.TrimSuffix(text, "+") + "plus"
	}
	keys := strings.Split(text, "+")
	var modifiers []string
	var base string
	for _, key := range keys {
		switch key {
		case "":
			return nil, invalidCuaKey("empty key in chord; use a key such as Return or a chord such as ctrl+s")
		case "cmd", "command", "super", "meta", "win", "shift", "option", "alt", "ctrl", "control", "fn":
			if len(keys) == 1 {
				return keys, nil
			}
			modifiers = append(modifiers, key)
			continue
		}
		if base != "" {
			return nil, invalidCuaKey("a chord takes modifiers and one base key")
		}
		base = key
		// The driver looks up physical key names. Other printable characters
		// can be entered with the text tool, but are not valid key names.
		if len(key) == 1 && strings.Contains("abcdefghijklmnopqrstuvwxyz0123456789=-[]';\\,/.`", key) {
			continue
		}
		// Mirror Cua Driver 0.73's platform-macos/input/keyboard.rs named
		// keys. Its lookup folds separators (e.g. Page_Down); forward the
		// accepted spelling so the native driver retains its key semantics.
		name := strings.ReplaceAll(strings.ReplaceAll(key, "_", ""), "-", "")
		switch name {
		case "equal", "equals":
			base = "="
		case "plus":
			// The macOS driver's named plus is Shift+=. Express it as a
			// chord so its window and desktop delivery paths agree.
			base = "="
			if !slices.Contains(keys, "shift") {
				modifiers = append(modifiers, "shift")
			}
		case "return", "enter", "kpenter", "numpadenter", "tab", "space", "delete", "backspace", "bksp",
			"escape", "esc", "command", "cmd", "super", "meta", "win", "shift", "capslock", "option", "alt", "control", "ctrl", "fn",
			"home", "end", "pageup", "pgup", "pagedown", "pgdn", "pgdown", "del", "forwarddelete", "fwddelete", "deleteforward",
			"left", "leftarrow", "arrowleft", "right", "rightarrow", "arrowright", "up", "uparrow", "arrowup", "down", "downarrow", "arrowdown",
			"f1", "f2", "f3", "f4", "f5", "f6", "f7", "f8", "f9", "f10", "f11", "f12":
		default:
			return nil, invalidCuaKey("unknown macOS key name; use a key such as Return or =, or use type to enter other characters")
		}
	}
	if base == "" {
		return nil, invalidCuaKey("a chord needs one base key after the modifiers")
	}
	return append(modifiers, base), nil
}

type invalidCuaKey string

func (err invalidCuaKey) Error() string { return "invalid_arguments: " + string(err) }
func (err invalidCuaKey) Unwrap() error { return ErrComputerActionRejected }
