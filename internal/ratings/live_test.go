package ratings

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/adapters/sqlite"
	"github.com/maksimsurmach/luxmed-watcher/adapters/znanylekarz"
	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	profiles "github.com/maksimsurmach/luxmed-watcher/watcher/ratings"
)

// Public examples only. Never depend on external availability or a specific score in CI.
func TestPublicProfiles(t *testing.T) {
	if os.Getenv("TEST_ZNANYLEKARZ") != "1" {
		t.Skip("requires opt-in live access")
	}
	ctx := t.Context()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "live.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	enableTestRatings(t, db)
	s := New(ctx, db, &znanylekarz.Client{})
	for _, name := range []string{"Tomasz Cedro", "Emil Niedziński"} {
		start := time.Now()
		p := s.lookup(enabled.ID, profiles.Slug(name))
		if !p.matches(domain.Appointment{DoctorName: name, CityName: "Warszawa", ServiceName: "Konsultacja kardiologiczna"}) {
			t.Errorf("unmatched profile %s: %+v", name, p)
		}
		t.Logf("cold lookup %s %+v", time.Since(start), p)
		start = time.Now()
		if cached := New(ctx, db, &znanylekarz.Client{}).lookup(enabled.ID, profiles.Slug(name)); cached != p {
			t.Error("changed after restart")
		}
		t.Logf("warm lookup %s", time.Since(start))
	}
}
