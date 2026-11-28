package luxmed

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/cookiejar"
	"strconv"
	"strings"
	"time"
)

const (
	portalURL          = "https://portalpacjenta.luxmed.pl"
	ReservationPageURL = portalURL + "/PatientPortal/NewPortal/Page/Reservation"
	LoginURL           = "/PatientPortal/Account/LogIn"
	XsrfTokenURL       = "/PatientPortal/NewPortal/security/getforgerytoken"
	maxResponseSize    = 8 << 20
	maxRetryWait       = 3 * time.Second
)

var (
	ErrAuthentication      = errors.New("luxmed authentication required or rejected")
	ErrCredentialsRejected = fmt.Errorf("luxmed login rejected: %w", ErrAuthentication)
	ErrUnavailable         = errors.New("luxmed temporarily unavailable")
	ErrBrowserBusy         = errors.New("luxmed browser is busy")
	ErrResponse            = errors.New("unexpected luxmed response")
)

// HTTPError reports an upstream status without including query parameters or response data.
type HTTPError struct {
	StatusCode     int
	RetryAfter     time.Duration
	path           string
	login          bool
	bookingNotSent bool
}

// RetryAfter returns the longest upstream retry delay in an error chain.
func RetryAfter(err error) time.Duration {
	switch value := err.(type) {
	case *HTTPError:
		return value.RetryAfter
	case interface{ Unwrap() []error }:
		var delay time.Duration
		for _, cause := range value.Unwrap() {
			delay = max(delay, RetryAfter(cause))
		}
		return delay
	default:
		if cause := errors.Unwrap(err); cause != nil {
			return RetryAfter(cause)
		}
		return 0
	}
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("luxmed %s: HTTP %d", e.path, e.StatusCode)
}

func (e *HTTPError) Is(target error) bool {
	return target == ErrUnavailable && (e.StatusCode == http.StatusTooManyRequests || e.StatusCode >= http.StatusInternalServerError)
}

// HTTPClient holds one account's session and is intended for serial use.
type HTTPClient struct {
	client      *http.Client
	baseURL     string
	accessToken string
	xsrfToken   string
	creds       Credentials
	authVersion uint64
	rawPayloads bool
	browser     bool
	workerKey   string
}

func NewHTTPClient(rawPayloads bool) *HTTPClient {
	return newHTTPClient(portalURL, rawPayloads)
}

func newHTTPClient(baseURL string, rawPayloads bool) *HTTPClient {
	return &HTTPClient{
		client: &http.Client{
			Timeout:       10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		baseURL:     baseURL,
		rawPayloads: rawPayloads,
	}
}

func (c *HTTPClient) Authenticate(ctx context.Context, creds Credentials) error {
	c.creds = creds
	c.accessToken = ""
	c.xsrfToken = ""
	c.client.Jar, _ = cookiejar.New(nil)
	if strings.TrimSpace(creds.Login) == "" || creds.Password == "" {
		return ErrCredentialsRejected
	}
	body, _ := json.Marshal(map[string]string{"login": creds.Login, "password": creds.Password})
	data, err := c.request(ctx, http.MethodPost, LoginURL, body)
	if RetryAfter(err) > 0 {
		return errors.Join(ErrUnavailable, err)
	}
	var status *HTTPError
	if errors.As(err, &status) && (status.StatusCode == http.StatusUnauthorized || status.StatusCode == http.StatusForbidden) {
		return fmt.Errorf("%w: %w", ErrCredentialsRejected, err)
	}
	if err != nil {
		return err
	}
	var result struct {
		Succeeded *bool  `json:"succeded"`
		Token     string `json:"token"`
	}
	if json.Unmarshal(data, &result) != nil || result.Succeeded == nil {
		return fmt.Errorf("luxmed login: %w", ErrResponse)
	}
	if !*result.Succeeded {
		return ErrCredentialsRejected
	}
	if strings.TrimSpace(result.Token) == "" {
		return fmt.Errorf("luxmed login missing token: %w", ErrResponse)
	}

	c.accessToken = result.Token
	data, err = c.request(ctx, http.MethodGet, XsrfTokenURL, nil)
	if ctx.Err() != nil {
		c.accessToken = ""
		return ctx.Err()
	}
	if errors.Is(err, ErrUnavailable) || RetryAfter(err) > 0 {
		c.accessToken = ""
		return errors.Join(ErrUnavailable, err)
	}
	// The read-only portal endpoints also work without an XSRF token on older deployments.
	var xsrf struct {
		Token string `json:"token"`
	}
	if err == nil && json.Unmarshal(data, &xsrf) == nil {
		c.xsrfToken = xsrf.Token
	}
	c.authVersion++
	return nil
}

func (c *HTTPClient) getJSON(ctx context.Context, endpoint string, target any) error {
	data, err := c.get(ctx, endpoint)
	if err != nil {
		return err
	}
	if json.Unmarshal(data, target) != nil {
		return fmt.Errorf("luxmed %s: %w", strings.SplitN(endpoint, "?", 2)[0], ErrResponse)
	}
	return nil
}

func (c *HTTPClient) get(ctx context.Context, endpoint string) ([]byte, error) {
	if c.browser {
		body, err := c.getWithRetry(ctx, endpoint)
		if status, ok := errors.AsType[*HTTPError](err); ok {
			if status.StatusCode == http.StatusUnauthorized {
				return nil, errors.Join(ErrAuthentication, err)
			}
			if status.StatusCode == http.StatusConflict {
				return nil, errors.Join(ErrBrowserBusy, err)
			}
		}
		return body, err
	}
	if c.accessToken == "" {
		if err := c.Authenticate(ctx, c.creds); err != nil {
			return nil, err
		}
	}
	data, err := c.getWithRetry(ctx, endpoint)
	var status *HTTPError
	if !errors.As(err, &status) || !status.login {
		return data, err
	}
	if status.RetryAfter <= 0 {
		if err := c.Authenticate(ctx, c.creds); err != nil {
			return nil, err
		}
		data, err = c.getWithRetry(ctx, endpoint)
		if !errors.As(err, &status) || !status.login {
			return data, err
		}
	}
	c.accessToken = ""
	if status.RetryAfter > 0 {
		return nil, errors.Join(ErrUnavailable, err)
	}
	return nil, errors.Join(ErrAuthentication, err)
}

func (c *HTTPClient) getWithRetry(ctx context.Context, endpoint string) ([]byte, error) {
	var err, previous error
	for attempt := range 3 {
		var data []byte
		data, err = c.request(ctx, http.MethodGet, endpoint, nil)
		if !errors.Is(err, ErrUnavailable) || attempt == 2 {
			if c.browser && previous != nil {
				if status, ok := errors.AsType[*HTTPError](err); ok && status.StatusCode == http.StatusConflict {
					// An earlier attempt reached upstream, even though the worker is now busy.
					return data, errors.Join(err, previous)
				}
			}
			return data, err
		}
		previous = err

		base := (200 * time.Millisecond) << attempt
		jitter := rand.N(base)
		delay := base + jitter
		var status *HTTPError
		if errors.As(err, &status) && status.RetryAfter > 0 {
			if status.RetryAfter > maxRetryWait {
				return nil, err
			}
			delay = max(base, status.RetryAfter) + jitter
		}
		// Let the scheduler honor long server backoff without blocking a worker.
		if delay > maxRetryWait {
			return nil, err
		}
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < delay {
			return nil, err
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, errors.Join(ctx.Err(), err)
		case <-timer.C:
		}
	}
	return nil, err
}

func (c *HTTPClient) request(ctx context.Context, method, endpoint string, body []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create luxmed request: %w", ErrResponse)
	}
	req.Header.Set("Accept", "application/json")
	if c.workerKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.workerKey)
	}
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.accessToken != "" {
		req.Header.Set("authorization-token", c.accessToken)
	}
	if c.xsrfToken != "" {
		req.Header.Set("X-XSRF-TOKEN", c.xsrfToken)
		if method == http.MethodPost {
			req.Header.Set("XSRF-TOKEN", c.xsrfToken)
			req.Header.Set("X-Requested-With", "XMLHttpRequest")
		}
	}
	resp, err := c.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// Transport errors may contain the URL and its sensitive query.
		return nil, fmt.Errorf("luxmed %s request failed: %w", req.URL.Path, ErrUnavailable)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		login := resp.StatusCode == http.StatusUnauthorized
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			location, err := resp.Location()
			login = err == nil && location.Host == req.URL.Host && location.Scheme == req.URL.Scheme &&
				strings.HasSuffix(strings.ToLower(location.Path), "/account/login")
		}
		return nil, &HTTPError{
			StatusCode:     resp.StatusCode,
			RetryAfter:     parseRetryAfter(resp.Header.Get("Retry-After"), time.Now()),
			path:           req.URL.Path,
			login:          login,
			bookingNotSent: c.browser && resp.Header.Get("X-Luxmed-Booking-Not-Sent") == "1",
		}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseSize+1))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("luxmed %s read failed: %w", req.URL.Path, ErrUnavailable)
	}
	if len(data) > maxResponseSize {
		return nil, fmt.Errorf("luxmed %s response exceeds %d bytes: %w", req.URL.Path, maxResponseSize, ErrResponse)
	}
	return data, nil
}

func parseRetryAfter(value string, now time.Time) time.Duration {
	if seconds, err := strconv.ParseUint(value, 10, 64); err == nil {
		const maxDuration = time.Duration(1<<63 - 1)
		if seconds > uint64(maxDuration/time.Second) {
			return maxDuration
		}
		return time.Duration(seconds) * time.Second
	}
	if until, err := http.ParseTime(value); err == nil {
		return max(0, until.Sub(now))
	}
	return 0
}
