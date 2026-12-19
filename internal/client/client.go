// Package client is a small HTTP client for the parts of Hindsight's API
// the provider uses: bank creation and deletion, and a bank's config
// overrides. Paths and bodies follow hindsight-api-slim
// (hindsight_api/api/http.py).
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrNotFound is returned when Hindsight answers 404, which for a bank's
// config means the bank does not exist (MemoryEngine._require_bank_exists).
var ErrNotFound = errors.New("not found")

// Client talks to one Hindsight API. The API key goes only into the
// Authorization header and never into an error or a log line.
type Client struct {
	base   string
	apiKey string
	http   *http.Client
}

// New builds a client for base (such as http://hindsight:8888) with key,
// which may be empty when the server runs without authentication.
func New(base, apiKey string, hc *http.Client) *Client {
	if hc == nil {
		hc = &http.Client{Timeout: 60 * time.Second}
	}
	return &Client{base: strings.TrimRight(base, "/"), apiKey: apiKey, http: hc}
}

// APIError is a non-2xx answer. Body is cut to 500 bytes.
type APIError struct {
	Method string
	Path   string
	Status int
	Body   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("%s %s: Hindsight answered %d: %s", e.Method, e.Path, e.Status, e.Body)
}

func (e *APIError) Is(target error) bool {
	return target == ErrNotFound && e.Status == http.StatusNotFound
}

func (c *Client) do(ctx context.Context, method, path string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("%s %s: encoding body: %w", method, path, err)
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		// A url.Error carries only the URL, which holds no key.
		return fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return fmt.Errorf("%s %s: reading answer: %w", method, path, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		s := string(raw)
		if len(s) > 500 {
			s = s[:500]
		}
		return &APIError{Method: method, Path: path, Status: resp.StatusCode, Body: s}
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("%s %s: decoding answer: %w", method, path, err)
		}
	}
	return nil
}

func bankPath(bank string) string {
	return "/v1/default/banks/" + url.PathEscape(bank)
}

// BankConfig is GET or PATCH .../config's answer: the resolved config and
// the bank's own overrides.
type BankConfig struct {
	BankID    string                     `json:"bank_id"`
	Config    map[string]json.RawMessage `json:"config"`
	Overrides map[string]json.RawMessage `json:"overrides"`
}

// GetConfig reads GET /v1/default/banks/{bank}/config. A missing bank is
// ErrNotFound.
func (c *Client) GetConfig(ctx context.Context, bank string) (*BankConfig, error) {
	var out BankConfig
	if err := c.do(ctx, http.MethodGet, bankPath(bank)+"/config", nil, &out); err != nil {
		return nil, err
	}
	if out.Overrides == nil {
		out.Overrides = map[string]json.RawMessage{}
	}
	return &out, nil
}

// PatchConfig sends PATCH .../config with {"updates": updates}. Hindsight
// merges it shallowly: a key replaces the stored value whole, a JSON null
// clears it, and keys left out are untouched.
func (c *Client) PatchConfig(ctx context.Context, bank string, updates map[string]json.RawMessage) (*BankConfig, error) {
	var out BankConfig
	body := map[string]any{"updates": updates}
	if err := c.do(ctx, http.MethodPatch, bankPath(bank)+"/config", body, &out); err != nil {
		return nil, err
	}
	if out.Overrides == nil {
		out.Overrides = map[string]json.RawMessage{}
	}
	return &out, nil
}

// CreateBank sends PUT /v1/default/banks/{bank} (create_or_update_bank)
// with body, which CreateBankRequest validates.
func (c *Client) CreateBank(ctx context.Context, bank string, body map[string]any) error {
	return c.do(ctx, http.MethodPut, bankPath(bank), body, nil)
}

// DeleteBank sends DELETE /v1/default/banks/{bank}, which removes the bank
// and every memory, entity and document in it.
func (c *Client) DeleteBank(ctx context.Context, bank string) error {
	return c.do(ctx, http.MethodDelete, bankPath(bank), nil, nil)
}
