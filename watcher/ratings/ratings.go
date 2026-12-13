// Package ratings defines the optional public profile lookup and cache ports.
// Lookups accept only a normalized name slug. Patient, city, specialty and
// appointment data stay inside the engine.
package ratings

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"
)

// ZnanyLekarz is scoped to the source for which the user opted in.
// Return an empty Profile for a miss and ErrLimited for a 403 or 429.
type ZnanyLekarz interface {
	Lookup(ctx context.Context, slug string) (Profile, error)
}

// Cache stores only public profiles. A miss returns sql.ErrNoRows.
// Any other read failure prevents an outbound request.
type Cache interface {
	DoctorProfile(ctx context.Context, source, slug string, now time.Time) (string, error)
	SaveDoctorProfile(ctx context.Context, source, slug, profile string, expires time.Time) error
}

var ErrLimited = errors.New("profile provider refused request")

const Source = "ZnanyLekarz"
const ProfileBase = "https://www.znanylekarz.pl/profil/"

var (
	polishLetters = strings.NewReplacer("ą", "a", "ć", "c", "ę", "e", "ł", "l", "ń", "n", "ó", "o", "ś", "s", "ź", "z", "ż", "z", " ", "-")
	validSlug     = regexp.MustCompile(`^[a-z]+(-[a-z]+)+$`)
)

// Normalize canonicalizes public profile labels for local comparisons.
func Normalize(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

// DoctorName removes titles and rejects incomplete names.
func DoctorName(s string) string {
	parts := strings.Fields(Normalize(s))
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

// Slug derives a restricted Polish profile slug from a full name.
func Slug(name string) string {
	s := polishLetters.Replace(DoctorName(name))
	if !ValidSlug(s) {
		return ""
	}
	return s
}

// Only public profile data is cached. Never follow links from the document or
// send the city, procedure, patient identity or LUX MED credentials to the site.
type Profile struct {
	Name, City, Specialty string
	Score                 float64
	Reviews               int
}

// ValidSlug rejects paths, query strings and malformed profile keys.
func ValidSlug(slug string) bool { return len(slug) <= 100 && validSlug.MatchString(slug) }
