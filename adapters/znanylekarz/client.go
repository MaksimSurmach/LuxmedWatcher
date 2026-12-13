// Package znanylekarz retrieves and parses public physician ratings.
package znanylekarz

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/watcher/ratings"
	"golang.org/x/net/html"
)

// Client uses the default HTTP transport unless the host supplies one.
// Use a dedicated transport without cookies or authorization headers.
type Client struct{ Transport http.RoundTripper }

var errUnavailable = errors.New("profile unavailable")

// Lookup fetches one public doctor page. Redirects are never followed.
func (c *Client) Lookup(ctx context.Context, slug string) (ratings.Profile, error) {
	if !ratings.ValidSlug(slug) {
		return ratings.Profile{}, errUnavailable
	}
	client := http.Client{Transport: c.Transport, Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ratings.ProfileBase+slug, nil)
	if err != nil {
		return ratings.Profile{}, err
	}
	req.Header.Set("User-Agent", "LuxmedWatcher/1.0 (+https://github.com/MaksimSurmach/LuxmedWatcher)")
	resp, err := client.Do(req)
	if err != nil {
		return ratings.Profile{}, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotFound, http.StatusGone:
		return ratings.Profile{}, nil
	case http.StatusForbidden, http.StatusTooManyRequests:
		return ratings.Profile{}, ratings.ErrLimited
	case http.StatusOK:
		return parseProfile(io.LimitReader(resp.Body, 2<<20), slug)
	default:
		return ratings.Profile{}, errUnavailable
	}
}

type structuredData struct {
	Type      string `json:"@type"`
	Name, URL string
	Items     []struct{ Name string } `json:"itemListElement"`
	Aggregate struct {
		Value float64 `json:"ratingValue"`
		Count int     `json:"reviewCount"`
		Best  float64 `json:"bestRating"`
	} `json:"aggregateRating"`
}

// Require both the breadcrumb identity and the Physician for this exact URL.
// Organization ratings and individual reviews are not doctor ratings.
func parseProfile(body io.Reader, slug string) (ratings.Profile, error) {
	var doctor, trail structuredData
	z := html.NewTokenizer(body)
	for {
		kind := z.Next()
		if kind == html.ErrorToken {
			if z.Err() != io.EOF {
				return ratings.Profile{}, errUnavailable
			}
			break
		}
		if kind != html.StartTagToken {
			continue
		}
		tag, more := z.TagName()
		if string(tag) != "script" {
			continue
		}
		ld := false
		for more {
			k, v, next := z.TagAttr()
			more = next
			if string(k) == "type" && string(v) == "application/ld+json" {
				ld = true
			}
		}
		if !ld || z.Next() != html.TextToken {
			continue
		}
		var d structuredData
		if json.Unmarshal(z.Text(), &d) != nil {
			return ratings.Profile{}, errUnavailable
		}
		switch d.Type {
		case "Physician":
			if doctor.Type != "" || d.URL != ratings.ProfileBase+slug {
				return ratings.Profile{}, errUnavailable
			}
			doctor = d
		case "BreadcrumbList":
			if trail.Type != "" {
				return ratings.Profile{}, errUnavailable
			}
			trail = d
		}
	}
	if doctor.Type == "" || len(trail.Items) != 4 {
		return ratings.Profile{}, errUnavailable
	}
	name := ratings.DoctorName(doctor.Name)
	if ratings.Slug(name) != slug || name != ratings.Normalize(trail.Items[3].Name) {
		return ratings.Profile{}, nil
	}
	a := doctor.Aggregate
	if a.Count <= 0 || a.Value < 1 || a.Value > 5 || a.Best != 5 {
		return ratings.Profile{}, nil
	}
	return ratings.Profile{Name: name, City: ratings.Normalize(trail.Items[2].Name), Specialty: ratings.Normalize(trail.Items[1].Name), Score: a.Value, Reviews: a.Count}, nil
}
