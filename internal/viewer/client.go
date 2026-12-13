// Package viewer requests short-lived interactive login tickets from the dashboard gateway.
package viewer

import (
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

	"github.com/maksimsurmach/luxmed-watcher/internal/security"
)

type Client struct {
	agent     string
	public    url.URL
	client    http.Client
	ticketKey string
}

func New(agent, public, ticketKey string) (*Client, error) {
	a, aErr := url.Parse(agent)
	p, pErr := url.Parse(public)
	if aErr != nil || pErr != nil || !validOrigin(a) || !validOrigin(p) || p.Scheme != "https" {
		return nil, errors.New("invalid Mini App URLs")
	}
	if ticketKey != "" && !security.ValidTicketKey(ticketKey) {
		return nil, errors.New("LUXMED_INTERNAL_KEY must be a 32-byte hex secret")
	}
	return &Client{
		agent: a.Scheme + "://" + a.Host, public: *p, ticketKey: ticketKey,
		client: http.Client{Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}, nil
}

func (m *Client) Origin() string {
	return m.public.Scheme + "://" + m.public.Host
}

func (m *Client) DashboardURL() string {
	return m.Origin() + "/app"
}

func (m *Client) Link(ctx context.Context, profileKey int64) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.agent+"/ticket/"+strconv.FormatInt(profileKey, 10), nil)
	if err != nil {
		return "", err
	}
	if m.ticketKey != "" {
		req.Header.Set("Authorization", "Bearer "+m.ticketKey)
	}
	res, err := m.client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("Mini App agent status %d", res.StatusCode)
	}
	var parsed struct{ Ticket string }
	if err := json.NewDecoder(io.LimitReader(res.Body, 512)).Decode(&parsed); err != nil || len(parsed.Ticket) != 64 {
		return "", errors.New("invalid viewer ticket response")
	}
	if _, err := hex.DecodeString(parsed.Ticket); err != nil {
		return "", errors.New("invalid viewer ticket response")
	}
	link := m.public
	link.Path = "/"
	link.RawQuery = url.Values{"ticket": {parsed.Ticket}}.Encode()
	return link.String(), nil
}

func validOrigin(u *url.URL) bool {
	return u != nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" && (u.Path == "" || u.Path == "/")
}
