package tumblebug

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"ai-api/internal/upstream"
)

// Client is the live CB-Tumblebug client. The portal reads through it; the
// live executor also uses its write calls (writer.go).
type Client struct {
	base     string
	user     string
	password string
	timeout  time.Duration
	http     *http.Client
}

func NewClient(base, user, password string, timeout time.Duration) *Client {
	return &Client{
		base:     strings.TrimRight(base, "/"),
		user:     user,
		password: password,
		timeout:  timeout,
		http:     &http.Client{}, // deadlines come from the context, so a write can wait longer
	}
}

func (c *Client) get(ctx context.Context, path string, out any) error {
	return c.do(ctx, c.timeout, http.MethodGet, path, nil, nil, out)
}

// do sends one request. in, when set, is sent as JSON. A write keeps the
// upstream's message on the error so the task can show it.
func (c *Client) do(ctx context.Context, timeout time.Duration, method, path string, q url.Values, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	u := c.base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return err
	}
	req.SetBasicAuth(c.user, c.password)
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if id := upstream.RequestID(ctx); id != "" {
		req.Header.Set("x-request-id", id)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return upstream.Wrap("tumblebug", path, 0, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return upstream.Wrap("tumblebug", path, resp.StatusCode, err)
	}
	if resp.StatusCode == http.StatusNotFound ||
		(resp.StatusCode == http.StatusInternalServerError && strings.Contains(string(raw), "no Node found")) {
		return ErrNotFound
	}
	if resp.StatusCode >= 300 {
		e := upstream.Wrap("tumblebug", path, resp.StatusCode, fmt.Errorf("status %d", resp.StatusCode)).(*upstream.Error)
		if method != http.MethodGet {
			e.Message = upstream.BodyMessage(raw)
		}
		return e
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return upstream.Wrap("tumblebug", path, resp.StatusCode, fmt.Errorf("decode: %w", err))
	}
	return nil
}

func (c *Client) Readyz(ctx context.Context) (Readyz, error) {
	var r Readyz
	return r, c.get(ctx, "/readyz", &r)
}

func (c *Client) ConnConfigs(ctx context.Context) ([]ConnConfig, error) {
	var r struct {
		ConnectionConfig []ConnConfig `json:"connectionconfig"`
	}
	return r.ConnectionConfig, c.get(ctx, "/connConfig", &r)
}

func (c *Client) Nodes(ctx context.Context, ns string) ([]Node, error) {
	var r struct {
		Node []Node `json:"node"`
	}
	return r.Node, c.get(ctx, "/ns/"+url.PathEscape(ns)+"/resources/node", &r)
}

func (c *Client) Spec(ctx context.Context, specID string) (Spec, error) {
	var s Spec
	return s, c.get(ctx, "/ns/system/resources/spec/"+url.PathEscape(specID), &s)
}
