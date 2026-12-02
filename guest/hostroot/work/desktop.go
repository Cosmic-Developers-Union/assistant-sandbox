//go:build linux && amd64

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const display = ":0"

type desktopSession struct{ environment []string }

type point struct {
	X int `json:"x"`
	Y int `json:"y"`
}

type desktopAction struct {
	point
	Type    string   `json:"type"`
	Button  string   `json:"button"`
	Text    string   `json:"text"`
	Keys    []string `json:"keys"`
	Path    []point  `json:"path"`
	ScrollX int      `json:"scroll_x"`
	ScrollY int      `json:"scroll_y"`
}

type computerScreenshot struct {
	Type     string `json:"type"`
	ImageURL string `json:"image_url"`
}

func startDesktop(ctx context.Context, diagnostic io.Writer) (*desktopSession, error) {
	// Firefox's nested sandboxes cannot start under UML. The browser runs
	// inside the Work guest with the same VM isolation as other guest tools.
	desktop := &desktopSession{environment: append(os.Environ(), "DISPLAY="+display,
		"MOZ_DISABLE_CONTENT_SANDBOX=1", "MOZ_DISABLE_RDD_SANDBOX=1", "MOZ_DISABLE_GPU_SANDBOX=1")}
	if err := desktop.start(ctx, diagnostic, "Xvfb", display, "-screen", "0", "1280x800x24", "-nolisten", "tcp"); err != nil {
		return nil, err
	}
	deadline, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	for desktop.input(deadline, nil, "getmouselocation") != nil {
		select {
		case <-deadline.Done():
			return nil, fmt.Errorf("desktop did not start: %w", deadline.Err())
		case <-time.After(40 * time.Millisecond):
		}
	}
	if err := desktop.start(ctx, diagnostic, "openbox"); err != nil {
		return nil, err
	}
	if err := desktop.start(ctx, diagnostic, "xterm", "-title", "Workspace", "-fa", "DejaVu Sans Mono", "-fs", "12", "-geometry", "100x28+28+28"); err != nil {
		return nil, err
	}
	return desktop, nil
}

func (desktop *desktopSession) start(ctx context.Context, diagnostic io.Writer, program string, args ...string) error {
	process := exec.CommandContext(ctx, program, args...) //nolint:gosec // Startup uses fixed guest programs.
	process.Env, process.Stderr = desktop.environment, diagnostic
	if err := process.Start(); err != nil {
		return fmt.Errorf("start %s: %w", program, err)
	}
	go func() { _ = process.Wait() }()
	return nil
}

func (desktop *desktopSession) handle(ctx context.Context, call request) response {
	actions := call.Actions
	if len(actions) == 0 && len(call.Action) > 0 {
		var action desktopAction
		if err := json.Unmarshal(call.Action, &action); err != nil {
			return fail(call, "invalid_request", err)
		}
		actions = []desktopAction{action}
	}
	if len(actions) == 0 || len(actions) > 64 {
		return fail(call, "invalid_request", errors.New("computer call requires 1 to 64 actions"))
	}
	deadline, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for _, action := range actions {
		if err := desktop.act(deadline, action); err != nil {
			return fail(call, "computer_error", err)
		}
	}
	process := exec.CommandContext(deadline, "import", "-window", "root", "png:-")
	process.Env = desktop.environment
	png, err := process.Output()
	if err != nil {
		return fail(call, "computer_error", fmt.Errorf("capture screenshot: %w", err))
	}
	return response{Type: "computer_call_output", CallID: call.CallID, Output: computerScreenshot{
		Type: "computer_screenshot", ImageURL: "data:image/png;base64," + base64.StdEncoding.EncodeToString(png),
	}}
}

func (desktop *desktopSession) act(ctx context.Context, action desktopAction) error {
	if len(action.Keys) > 8 {
		return errors.New("at most 8 keys are supported")
	}
	if action.Type == "keypress" || len(action.Keys) == 0 {
		return desktop.apply(ctx, action)
	}
	keys := keyCombo(action.Keys)
	pressed := desktop.input(ctx, nil, "keydown", "--", keys)
	if pressed == nil {
		pressed = desktop.apply(ctx, action)
	}
	release, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	return errors.Join(pressed, desktop.input(release, nil, "keyup", "--", keys))
}

func (desktop *desktopSession) apply(ctx context.Context, action desktopAction) error {
	move := []string{"mousemove", strconv.Itoa(action.X), strconv.Itoa(action.Y)}
	switch action.Type {
	case "screenshot":
		return nil
	case "move":
		return desktop.input(ctx, nil, move...)
	case "click", "double_click":
		buttons := map[string]string{"": "1", "left": "1", "middle": "2", "right": "3", "back": "8", "forward": "9"}
		button := buttons[action.Button]
		if button == "" {
			return errors.New("unsupported mouse button")
		}
		if action.Type == "double_click" {
			return desktop.input(ctx, nil, append(move, "click", "--repeat", "2", "--delay", "90", button)...)
		}
		return desktop.input(ctx, nil, append(move, "click", button)...)
	case "scroll":
		args := appendScroll(move, action.ScrollX, "6", "7")
		return desktop.input(ctx, nil, appendScroll(args, action.ScrollY, "4", "5")...)
	case "drag":
		return desktop.drag(ctx, action.Path)
	case "keypress":
		if len(action.Keys) == 0 {
			return errors.New("keypress requires at least one key")
		}
		return desktop.input(ctx, nil, "key", "--clearmodifiers", "--", keyCombo(action.Keys))
	case "type":
		return desktop.input(ctx, strings.NewReader(action.Text), "type", "--clearmodifiers", "--delay", "0", "--file", "-")
	case "wait":
		select {
		case <-time.After(time.Second):
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	default:
		return fmt.Errorf("unsupported desktop action %q", action.Type)
	}
}

func (desktop *desktopSession) drag(ctx context.Context, path []point) error {
	if len(path) < 2 || len(path) > 256 {
		return errors.New("drag requires 2 to 256 points")
	}
	args := []string{"mousemove", strconv.Itoa(path[0].X), strconv.Itoa(path[0].Y), "mousedown", "1"}
	for _, position := range path[1:] {
		args = append(args, "mousemove", strconv.Itoa(position.X), strconv.Itoa(position.Y))
	}
	if err := desktop.input(ctx, nil, append(args, "mouseup", "1")...); err != nil {
		release, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		return errors.Join(err, desktop.input(release, nil, "mouseup", "1"))
	}
	return nil
}

func appendScroll(args []string, delta int, negative, positive string) []string {
	if delta == 0 {
		return args
	}
	button := positive
	if delta < 0 {
		button = negative
	}
	units := delta / 100
	steps := max(1, min(20, max(units, -units)))
	return append(args, "click", "--repeat", strconv.Itoa(steps), button)
}

func keyCombo(keys []string) string {
	names := make([]string, len(keys))
	for i, key := range keys {
		names[i] = keyName(key)
	}
	return strings.Join(names, "+")
}

func keyName(key string) string {
	aliases := map[string]string{
		"ALT": "Alt", "ARROWDOWN": "Down", "ARROWLEFT": "Left", "ARROWRIGHT": "Right", "ARROWUP": "Up",
		"BACKSPACE": "BackSpace", "CMD": "Super", "CTRL": "Control", "CONTROL": "Control", "COMMAND": "Super",
		"DELETE": "Delete", "DOWN": "Down", "END": "End", "ENTER": "Return", "ESC": "Escape", "ESCAPE": "Escape",
		"HOME": "Home", "LEFT": "Left", "META": "Super", "PAGEDOWN": "Page_Down", "PAGEUP": "Page_Up",
		"RETURN": "Return", "RIGHT": "Right", "SHIFT": "Shift", "SPACE": "space", "SUPER": "Super", "TAB": "Tab", "UP": "Up",
	}
	if name, ok := aliases[strings.ToUpper(key)]; ok {
		return name
	}
	if len(key) == 1 {
		return strings.ToLower(key)
	}
	return key
}

func (desktop *desktopSession) input(ctx context.Context, text io.Reader, args ...string) error {
	process := exec.CommandContext(ctx, "xdotool", args...) //nolint:gosec // Arguments are passed to the guest desktop tool without a shell.
	process.Env, process.Stdin = desktop.environment, text
	output, err := process.CombinedOutput()
	if err != nil {
		return fmt.Errorf("desktop input: %w: %s", err, strings.TrimSpace(string(output)))
	}
	return nil
}
