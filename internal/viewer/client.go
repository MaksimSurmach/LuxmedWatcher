// Package viewer requests short-lived interactive login tickets from the dashboard gateway.
package viewer

import (
	"context"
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

func (m *Client) MiniAppURL() string {
	return m.Origin() + "/mini"
}

func (m *Client) Link(ctx context.Context, profileKey int64) (string, error) {
	ticket, err := RequestTicket(ctx, &m.client, m.agent+"/ticket/"+strconv.FormatInt(profileKey, 10), m.ticketKey)
	if err != nil {
		return "", err
	}
	link := m.public
	link.Path = "/"
	link.RawQuery = url.Values{"ticket": {ticket}}.Encode()
	return link.String(), nil
}

// RequestTicket uses the same wire format for the private gateway and browser worker.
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

func validOrigin(u *url.URL) bool {
	return u != nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && u.User == nil && u.RawQuery == "" && u.Fragment == "" && (u.Path == "" || u.Path == "/")
}
