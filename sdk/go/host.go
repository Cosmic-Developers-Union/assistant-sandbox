// SPDX-License-Identifier: PolyForm-Noncommercial-1.0.0

package sandbox

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// HostClient reconnects to sandbox resources owned by a running local Host.
type HostClient struct {
	base   string
	token  string
	client *http.Client
}

type HostSandbox struct {
	host HostClient
	ID   string
}

type HostInfo struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	Shells    []uint64  `json:"shells"`
}

type HostEvent struct {
	Sequence int `json:"sequence"`
	Event
}

func ConnectHost(address, token string) (HostClient, error) {
	endpoint, err := url.Parse(address)
	if err != nil || endpoint.Scheme != "http" || endpoint.Hostname() != "127.0.0.1" ||
		endpoint.Port() == "" || endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" ||
		(endpoint.Path != "" && endpoint.Path != "/") {
		return HostClient{}, errors.New("expected a local sandbox Host URL with a port")
	}
	if token == "" {
		return HostClient{}, errors.New("a sandbox Host bearer token is required")
	}
	return HostClient{base: endpoint.Scheme + "://" + endpoint.Host, token: token, client: &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (h HostClient) List(ctx context.Context) ([]HostInfo, error) {
	var result []HostInfo
	err := h.json(ctx, "GET", "/v1/sandboxes", nil, &result)
	return result, err
}

func (h HostClient) Create(ctx context.Context, options Options) (HostSandbox, error) {
	var result HostInfo
	if err := h.json(ctx, "POST", "/v1/sandboxes", options, &result); err != nil {
		return HostSandbox{}, err
	}
	return HostSandbox{host: h, ID: result.ID}, nil
}

func (h HostClient) Attach(ctx context.Context, id string) (HostSandbox, error) {
	if len(id) != 32 {
		return HostSandbox{}, errors.New("invalid sandbox ID")
	}
	if _, err := hex.DecodeString(id); err != nil {
		return HostSandbox{}, errors.New("invalid sandbox ID")
	}
	guest := HostSandbox{host: h, ID: id}
	_, err := guest.Info(ctx)
	return guest, err
}

func (s HostSandbox) endpoint() string { return "/v1/sandboxes/" + s.ID }

func (s HostSandbox) Destroy(ctx context.Context) error {
	return s.host.json(ctx, "DELETE", s.endpoint(), nil, nil)
}

func (s HostSandbox) Info(ctx context.Context) (HostInfo, error) {
	var result HostInfo
	err := s.host.json(ctx, "GET", s.endpoint(), nil, &result)
	return result, err
}

func (s HostSandbox) OpenShell(ctx context.Context) (uint64, error) {
	var result struct{ ID uint64 }
	err := s.host.json(ctx, "POST", s.endpoint()+"/shells", nil, &result)
	return result.ID, err
}

func (s HostSandbox) CloseShell(ctx context.Context, id uint64) error {
	return s.host.json(ctx, "DELETE", s.endpoint()+"/shells/"+strconv.FormatUint(id, 10), nil, nil)
}

func (s HostSandbox) Run(ctx context.Context, shell uint64, script string, options ExecOptions) (uint64, error) {
	path := s.endpoint()
	if shell != 0 {
		path += "/shells/" + strconv.FormatUint(shell, 10)
	}
	command := struct {
		Script      string `json:"script"`
		TimeoutMS   int64  `json:"timeout_ms,omitempty"`
		OutputLimit *int   `json:"output_limit,omitempty"`
	}{script, options.Timeout.Milliseconds(), options.OutputLimit}
	if options.Timeout > 0 && command.TimeoutMS == 0 {
		command.TimeoutMS = 1
	}
	var result struct{ ID uint64 }
	err := s.host.json(ctx, "POST", path+"/runs", command, &result)
	return result.ID, err
}

func (s HostSandbox) Cancel(ctx context.Context, run uint64) error {
	return s.host.json(ctx, "POST", s.endpoint()+"/runs/"+strconv.FormatUint(run, 10)+"/cancel", nil, nil)
}

// Events streams the run's events after the given sequence number.
func (s HostSandbox) Events(ctx context.Context, run uint64, after int) (io.ReadCloser, error) {
	return s.host.request(ctx, "GET", fmt.Sprintf("%s/runs/%d/events?after=%d", s.endpoint(), run, after), nil)
}

func (s HostSandbox) DesktopFrame(ctx context.Context, actions ...DesktopAction) ([]byte, error) {
	if actions == nil {
		actions = []DesktopAction{}
	}
	body, err := s.host.request(ctx, "POST", s.endpoint()+"/desktop/frames", actions)
	if err != nil {
		return nil, err
	}
	defer func() { _ = body.Close() }()
	return io.ReadAll(io.LimitReader(body, maxFrame))
}

func (s HostSandbox) DesktopURL(ctx context.Context) (string, error) {
	var result struct{ URL string }
	if err := s.host.json(ctx, "POST", s.endpoint()+"/desktop/view", nil, &result); err != nil {
		return "", err
	}
	return s.host.base + result.URL, nil
}

func (h HostClient) json(ctx context.Context, method, path string, input, result any) error {
	body, err := h.request(ctx, method, path, input)
	if err != nil {
		return err
	}
	defer func() { _ = body.Close() }()
	if result != nil {
		return json.NewDecoder(body).Decode(result)
	}
	return nil
}

func (h HostClient) request(ctx context.Context, method, path string, input any) (io.ReadCloser, error) {
	var payload io.Reader
	if input != nil {
		data, err := json.Marshal(input)
		if err != nil {
			return nil, err
		}
		payload = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, h.base+path, payload)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+h.token)
	response, err := h.client.Do(req)
	if err != nil {
		return nil, err
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		defer func() { _ = response.Body.Close() }()
		message, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		return nil, fmt.Errorf("sandbox Host returned %s: %s", response.Status, bytes.TrimSpace(message))
	}
	return response.Body, nil
}
