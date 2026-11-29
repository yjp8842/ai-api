package aiapp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"ai-api/internal/upstream"
)

// Client is the live AI-App client. The portal reads through it; the live
// executor also uses its write calls (writer.go).
type Client struct {
	base    string
	token   string
	timeout time.Duration
	http    *http.Client
}

func NewClient(base, token string, timeout time.Duration) *Client {
	return &Client{base: strings.TrimRight(base, "/"), token: token, timeout: timeout, http: &http.Client{}}
}

func (c *Client) get(ctx context.Context, path string, q url.Values, out any) error {
	return c.do(ctx, http.MethodGet, path, q, nil, out)
}

// do sends one request. in, when set, is sent as JSON. A write keeps
// AI-App's {"message"} on the error so the task can show it.
func (c *Client) do(ctx context.Context, method, path string, q url.Values, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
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
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if id := upstream.RequestID(ctx); id != "" {
		req.Header.Set("x-request-id", id)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return upstream.Wrap("ai-app", path, 0, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return upstream.Wrap("ai-app", path, resp.StatusCode, err)
	}
	if resp.StatusCode == http.StatusNotFound && method == http.MethodGet {
		return ErrNotFound
	}
	if resp.StatusCode >= 300 {
		e := upstream.Wrap("ai-app", path, resp.StatusCode, fmt.Errorf("status %d", resp.StatusCode)).(*upstream.Error)
		if method != http.MethodGet {
			e.Message = upstream.BodyMessage(raw)
		}
		return e
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return upstream.Wrap("ai-app", path, resp.StatusCode, fmt.Errorf("decode: %w", err))
	}
	return nil
}

// getAll pages through a list endpoint until total is reached.
func getAll[T any](ctx context.Context, c *Client, path string, q url.Values, field func(*pageOf[T]) []T) ([]T, error) {
	if q == nil {
		q = url.Values{}
	}
	var all []T
	for offset := 0; ; {
		q.Set("limit", "1000")
		q.Set("offset", strconv.Itoa(offset))
		var p pageOf[T]
		if err := c.get(ctx, path, q, &p); err != nil {
			return nil, err
		}
		items := field(&p)
		all = append(all, items...)
		offset += len(items)
		if len(items) == 0 || offset >= p.Total {
			return all, nil
		}
	}
}

type pageOf[T any] struct {
	Deployments []T `json:"deployments"`
	Endpoints   []T `json:"endpoints"`
	Apps        []T `json:"apps"`
	Total       int `json:"total"`
}

func (c *Client) Status(ctx context.Context) (Status, error) {
	var s Status
	return s, c.get(ctx, "/status", nil, &s)
}

func (c *Client) Runtimes(ctx context.Context) ([]Runtime, error) {
	var r struct {
		Runtimes []Runtime `json:"runtimes"`
	}
	return r.Runtimes, c.get(ctx, "/runtimes", nil, &r)
}

func (c *Client) Models(ctx context.Context, mq ModelQuery) (ModelList, error) {
	q := url.Values{}
	if mq.Task != "" {
		q.Set("task", mq.Task)
	}
	if mq.RuntimeID != "" {
		q.Set("runtimeId", mq.RuntimeID)
	}
	if mq.Deployable != nil {
		q.Set("deployable", strconv.FormatBool(*mq.Deployable))
	}
	if mq.Verified != nil {
		q.Set("verified", strconv.FormatBool(*mq.Verified))
	}
	if mq.Limit > 0 {
		q.Set("limit", strconv.Itoa(mq.Limit))
	}
	if mq.Offset > 0 {
		q.Set("offset", strconv.Itoa(mq.Offset))
	}
	var l ModelList
	return l, c.get(ctx, "/models", q, &l)
}

func (c *Client) Model(ctx context.Context, id string) (Model, error) {
	var m Model
	return m, c.get(ctx, "/models/"+url.PathEscape(id), nil, &m)
}

func (c *Client) Apps(ctx context.Context) ([]App, error) {
	return getAll(ctx, c, "/apps", nil, func(p *pageOf[App]) []App { return p.Apps })
}

func (c *Client) Deployments(ctx context.Context, ns string) ([]Deployment, error) {
	q := url.Values{}
	if ns != "" {
		q.Set("nsId", ns)
	}
	return getAll(ctx, c, "/deployments", q, func(p *pageOf[Deployment]) []Deployment { return p.Deployments })
}

func (c *Client) Deployment(ctx context.Context, id string) (Deployment, error) {
	var d Deployment
	return d, c.get(ctx, "/deployments/"+url.PathEscape(id), nil, &d)
}

func (c *Client) Progress(ctx context.Context, id string) (Progress, error) {
	var p Progress
	return p, c.get(ctx, "/deployments/"+url.PathEscape(id)+"/progress", nil, &p)
}

func (c *Client) Logs(ctx context.Context, id string) (Logs, error) {
	var l Logs
	return l, c.get(ctx, "/deployments/"+url.PathEscape(id)+"/logs", nil, &l)
}

func (c *Client) Endpoints(ctx context.Context, ns string) ([]Endpoint, error) {
	q := url.Values{}
	if ns != "" {
		q.Set("nsId", ns)
	}
	return getAll(ctx, c, "/endpoints", q, func(p *pageOf[Endpoint]) []Endpoint { return p.Endpoints })
}
