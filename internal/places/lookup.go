// Package places resolves public Polish facility addresses only after an explicit user action.
package places

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

var ErrUnknown = errors.New("facility coordinates unavailable")

// LookupPL sends a public street address to GUGiK. Never pass patient information or a user's origin.
func LookupPL(ctx context.Context, address string) (model.Point, error) {
	if len(address) > 300 || !strings.ContainsFunc(address, unicode.IsDigit) {
		return model.Point{}, ErrUnknown
	}
	query := "https://services.gugik.gov.pl/uug/?request=GetAddress&srid=4326&address=" + url.QueryEscape(address)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, query, nil)
	if err != nil {
		return model.Point{}, ErrUnknown
	}
	client := http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return model.Point{}, ErrUnknown
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return model.Point{}, ErrUnknown
	}
	return decode(address, io.LimitReader(res.Body, 65536))
}

func decode(address string, r io.Reader) (model.Point, error) {
	var result struct {
		Results map[string]struct{ City, Street, Number, X, Y string }
	}
	if err := json.NewDecoder(r).Decode(&result); err != nil || len(result.Results) != 1 {
		return model.Point{}, ErrUnknown
	}
	match := result.Results["1"]
	street := strings.ToLower(match.Street)
	for _, prefix := range []string{"ulica ", "aleja ", "aleje ", "plac "} {
		street = strings.TrimPrefix(street, prefix)
	}
	// Near matches, like another number on the same street, can be kilometres away.
	address = " " + strings.ToLower(strings.NewReplacer(",", " ", ".", " ").Replace(address)) + " "
	for _, part := range []string{match.City, street, match.Number} {
		if part == "" || !strings.Contains(address, " "+strings.ToLower(part)+" ") {
			return model.Point{}, ErrUnknown
		}
	}
	lat, e1 := strconv.ParseFloat(match.Y, 64)
	lon, e2 := strconv.ParseFloat(match.X, 64)
	p := model.Point{Lat: lat, Lon: lon}
	if e1 != nil || e2 != nil || !p.Valid() || lat < 48 || lat > 56 || lon < 14 || lon > 25 {
		return model.Point{}, ErrUnknown
	}
	return p, nil
}
