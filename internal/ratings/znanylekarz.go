package ratings

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

const source = "ZnanyLekarz"
const profileBase = "https://www.znanylekarz.pl/profil/"

var (
	errUnavailable = errors.New("profile unavailable")
	errLimited     = errors.New("profile provider refused request")
	polishLetters  = strings.NewReplacer("ą", "a", "ć", "c", "ę", "e", "ł", "l", "ń", "n", "ó", "o", "ś", "s", "ź", "z", "ż", "z", " ", "-")
	validSlug      = regexp.MustCompile(`^[a-z]+(-[a-z]+)+$`)
)

func normalize(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

func doctorName(s string) string {
	parts := strings.Fields(normalize(s))
	for len(parts) > 0 {
		switch strings.TrimSuffix(parts[0], ".") {
		case "lek", "dr", "prof", "hab", "n", "med", "mgr", "dent", "spec":
			parts = parts[1:]
		default:
			if len(parts) < 2 {
				return ""
			}
			return strings.Join(parts, " ")
		}
	}
	return ""
}

func profileSlug(name string) string {
	s := polishLetters.Replace(doctorName(name))
	if len(s) > 100 || !validSlug.MatchString(s) {
		return ""
	}
	return s
}

// Only public profile data is cached. Never follow links from the document or
// send the city, procedure, patient identity or LUX MED credentials to the site.
type profile struct {
	Name, City, Specialty string
	Score                 float64
	Reviews               int
}

func fetchProfile(ctx context.Context, client *http.Client, slug string) (profile, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, profileBase+slug, nil)
	if err != nil {
		return profile{}, err
	}
	req.Header.Set("User-Agent", "LuxmedWatcher/1.0 (+https://github.com/MaksimSurmach/LuxmedWatcher)")
	resp, err := client.Do(req)
	if err != nil {
		return profile{}, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotFound, http.StatusGone:
		return profile{}, nil
	case http.StatusForbidden, http.StatusTooManyRequests:
		return profile{}, errLimited
	case http.StatusOK:
		return parseProfile(io.LimitReader(resp.Body, 2<<20), slug)
	default:
		return profile{}, errUnavailable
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
func parseProfile(body io.Reader, slug string) (profile, error) {
	var doctor, trail structuredData
	z := html.NewTokenizer(body)
	for {
		kind := z.Next()
		if kind == html.ErrorToken {
			if z.Err() != io.EOF {
				return profile{}, errUnavailable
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
			return profile{}, errUnavailable
		}
		switch d.Type {
		case "Physician":
			if doctor.Type != "" || d.URL != profileBase+slug {
				return profile{}, errUnavailable
			}
			doctor = d
		case "BreadcrumbList":
			if trail.Type != "" {
				return profile{}, errUnavailable
			}
			trail = d
		}
	}
	if doctor.Type == "" || len(trail.Items) != 4 {
		return profile{}, errUnavailable
	}
	name := doctorName(doctor.Name)
	if profileSlug(name) != slug || name != normalize(trail.Items[3].Name) {
		return profile{}, nil
	}
	a := doctor.Aggregate
	if a.Count <= 0 || a.Value < 1 || a.Value > 5 || a.Best != 5 {
		return profile{}, nil
	}
	return profile{name, normalize(trail.Items[2].Name), normalize(trail.Items[1].Name), a.Value, a.Count}, nil
}
