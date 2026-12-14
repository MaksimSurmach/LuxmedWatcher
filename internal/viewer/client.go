// Package viewer requests short-lived interactive login tickets from the dashboard gateway.
package viewer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"

	"github.com/maksimsurmach/luxmed-watcher/internal/security"
)

type Client struct {
	public url.URL
	issue  func(context.Context, int64) (string, error)
}

// LoopbackHTTP is the only cleartext exception for a standalone dashboard.
func LoopbackHTTP(u *url.URL) bool {
	return u.Scheme == "http" && (u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback())
}

// New builds links with a ticket issuer owned by the host.
func New(public string, issue func(context.Context, int64) (string, error)) (*Client, error) {
	p, err := url.Parse(public)
	if err != nil || p.Scheme != "https" && !LoopbackHTTP(p) || p.Hostname() == "" || p.User != nil ||
		(p.Path != "" && p.Path != "/") || p.RawQuery != "" || p.ForceQuery || p.Fragment != "" || issue == nil {
		return nil, errors.New("invalid Mini App settings")
	}
	return &Client{public: *p, issue: issue}, nil
}

func (m *Client) Origin() string {
	return m.public.Scheme + "://" + m.public.Host
}

func (m *Client) MiniAppURL() string {
	return m.Origin() + "/mini"
}

// Ticket is returned only to an authenticated API caller, never in a chat URL.
func (m *Client) Ticket(ctx context.Context, profileKey int64) (string, error) {
	return m.issue(ctx, profileKey)
}

// RequestTicket asks a separately deployed browser worker for its WebSocket ticket.
func RequestTicket(ctx context.Context, client *http.Client, endpoint, key string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return "", err
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("viewer ticket status %d", res.StatusCode)
	}
	const limit = 512
	body, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	var parsed struct{ Ticket string }
	if err != nil || len(body) > limit || json.Unmarshal(body, &parsed) != nil || !security.ValidTicketKey(parsed.Ticket) {
		return "", errors.New("invalid viewer ticket response")
	}
	return parsed.Ticket, nil
}
