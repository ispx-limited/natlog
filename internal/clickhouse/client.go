// Package clickhouse talks to ClickHouse over its HTTP interface: inserts
// in RowBinary, queries with server-side parameters returning JSON rows,
// and the DDL natlog needs. Using HTTP keeps ClickHouse out of the Go
// dependency list; the native protocol would be faster per byte but the
// insert path is already bounded by the store, not the wire.
package clickhouse

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Config is the connection.
type Config struct {
	URL      string
	Database string
	Username string
	Password string
	// InsecureSkipVerify disables certificate checks on an https URL.
	InsecureSkipVerify bool
	Timeout            time.Duration
}

// Client is a connection to one ClickHouse server or load balancer.
type Client struct {
	cfg  Config
	base *url.URL
	http *http.Client
}

// Error is a non-200 answer from ClickHouse, with the server's own text,
// which names the column or syntax at fault.
type Error struct {
	Status int
	Body   string
}

func (e *Error) Error() string {
	return fmt.Sprintf("clickhouse: HTTP %d: %s", e.Status, strings.TrimSpace(e.Body))
}

// New prepares a client. It does not connect; Ping does.
func New(cfg Config) (*Client, error) {
	if cfg.URL == "" {
		return nil, errors.New("clickhouse: url is required")
	}
	u, err := url.Parse(cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("clickhouse: url: %w", err)
	}
	if cfg.Database == "" {
		cfg.Database = "natlog"
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 60 * time.Second
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = 8
	if cfg.InsecureSkipVerify {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // operator's explicit choice for a lab certificate
	}
	return &Client{cfg: cfg, base: u, http: &http.Client{Transport: transport, Timeout: cfg.Timeout}}, nil
}

// Database is the database every statement runs in.
func (c *Client) Database() string { return c.cfg.Database }

func (c *Client) request(ctx context.Context, params url.Values, body io.Reader) (*http.Response, error) {
	u := *c.base
	q := u.Query()
	for k, vs := range params {
		for _, v := range vs {
			q.Add(k, v)
		}
	}
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), body)
	if err != nil {
		return nil, err
	}
	if c.cfg.Username != "" {
		req.Header.Set("X-ClickHouse-User", c.cfg.Username)
		req.Header.Set("X-ClickHouse-Key", c.cfg.Password)
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	return c.http.Do(req)
}

func drain(resp *http.Response) error {
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		return &Error{Status: resp.StatusCode, Body: string(b)}
	}
	return nil
}

// Exec runs a statement with no result, such as DDL.
func (c *Client) Exec(ctx context.Context, query string) error {
	params := url.Values{"database": {c.cfg.Database}}
	resp, err := c.request(ctx, params, strings.NewReader(query))
	if err != nil {
		return fmt.Errorf("clickhouse: %w", err)
	}
	return drain(resp)
}

// ExecDefaultDB runs a statement outside any database, for CREATE DATABASE.
func (c *Client) ExecDefaultDB(ctx context.Context, query string) error {
	resp, err := c.request(ctx, url.Values{}, strings.NewReader(query))
	if err != nil {
		return fmt.Errorf("clickhouse: %w", err)
	}
	return drain(resp)
}

// Insert writes a RowBinary body into table's columns.
func (c *Client) Insert(ctx context.Context, table string, columns []string, body []byte) error {
	q := fmt.Sprintf("INSERT INTO %s (%s) FORMAT RowBinary", table, strings.Join(columns, ", "))
	params := url.Values{"database": {c.cfg.Database}, "query": {q}}
	resp, err := c.request(ctx, params, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("clickhouse: insert %s: %w", table, err)
	}
	if err := drain(resp); err != nil {
		return fmt.Errorf("insert %s: %w", table, err)
	}
	return nil
}

// Query runs a SELECT with server-side parameters ({name:Type} in the
// text, values here) and decodes each JSON row into dst's element type.
// Parameters never touch the query text, which is what makes a lookup
// built from an HTTP request safe.
func (c *Client) Query(ctx context.Context, query string, params map[string]string, each func(json.RawMessage) error) error {
	values := url.Values{"database": {c.cfg.Database}, "default_format": {"JSONEachRow"}}
	for k, v := range params {
		values.Set("param_"+k, v)
	}
	resp, err := c.request(ctx, values, strings.NewReader(query))
	if err != nil {
		return fmt.Errorf("clickhouse: query: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return &Error{Status: resp.StatusCode, Body: string(b)}
	}
	dec := json.NewDecoder(resp.Body)
	for {
		var row json.RawMessage
		if err := dec.Decode(&row); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("clickhouse: decode row: %w", err)
		}
		if err := each(row); err != nil {
			return err
		}
	}
}

// Ping checks the server answers, as readiness does.
func (c *Client) Ping(ctx context.Context) error {
	resp, err := c.request(ctx, url.Values{}, strings.NewReader("SELECT 1"))
	if err != nil {
		return fmt.Errorf("clickhouse: %w", err)
	}
	return drain(resp)
}
