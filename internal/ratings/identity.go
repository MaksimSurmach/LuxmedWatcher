package ratings

import (
	"strings"
	"sync"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	profiles "github.com/maksimsurmach/luxmed-watcher/watcher/ratings"
)

// A public profile has no LUX MED ID. Remember conflicting IDs locally so
// opening just one of the namesakes later cannot undo the ambiguity.
type identity struct {
	name   string
	cityID int
	city   string
}

func identityOf(a domain.Appointment) identity {
	key := identity{name: profiles.DoctorName(a.DoctorName), cityID: a.CityID}
	if key.cityID == 0 {
		key.city = profiles.Normalize(a.CityName)
	}
	return key
}

type observation struct {
	id      int // zero means multiple IDs
	expires time.Time
}

type identities struct {
	mu        sync.Mutex
	known     map[identity]observation
	nextPurge time.Time
}

func (ids *identities) observe(count int, at func(int) domain.Appointment) {
	ids.mu.Lock()
	defer ids.mu.Unlock()
	now := time.Now()
	if ids.known == nil {
		ids.known = make(map[identity]observation)
	}
	if !now.Before(ids.nextPurge) {
		for k, v := range ids.known {
			if !now.Before(v.expires) {
				delete(ids.known, k)
			}
		}
		ids.nextPurge = now.Add(time.Hour)
	}
	for i := range count {
		item := at(i)
		if item.DoctorID <= 0 {
			continue
		}
		key := identityOf(item)
		if key.name == "" {
			continue
		}
		id := item.DoctorID
		if prev, ok := ids.known[key]; ok && now.Before(prev.expires) && prev.id != id {
			id = 0
		}
		ids.known[key] = observation{id, now.Add(7 * 24 * time.Hour)}
	}
}

func (ids *identities) ambiguous(a domain.Appointment) bool {
	key := identityOf(a)
	ids.mu.Lock()
	defer ids.mu.Unlock()
	v, ok := ids.known[key]
	return ok && v.id == 0 && time.Now().Before(v.expires)
}

// ObserveDirectory never fetches a profile. Only a selected doctor or visible
// slot may trigger a request.
func (s *Service) ObserveDirectory(cityID int, doctors []domain.Doctor) {
	if s == nil {
		return
	}
	s.ids.observe(len(doctors), func(i int) domain.Appointment {
		d := doctors[i]
		return domain.Appointment{DoctorID: d.ID, DoctorName: d.FirstName + " " + d.LastName, CityID: cityID}
	})
}

// ObserveAppointments includes doctors outside the notification preview.
// No profile requests or database writes are made here.
func (s *Service) ObserveAppointments(items []domain.Appointment) {
	if s == nil {
		return
	}
	s.ids.observe(len(items), func(i int) domain.Appointment { return items[i] })
}

// Choosing an exact LUX MED doctor doesn't prove ownership of a public URL.
// Require an identifiable specialty even for an exact watch.
func (p profile) matches(a domain.Appointment) bool {
	return p.Name != "" && p.Name == profiles.DoctorName(a.DoctorName) && p.City != "" && p.City == profiles.Normalize(a.CityName) &&
		p.Specialty != "" && p.Specialty == serviceSpecialty(a.ServiceName) && p.Score >= 1 && p.Score <= 5 && p.Reviews > 0
}

func serviceSpecialty(service string) string {
	service = profiles.Normalize(service)
	switch service {
	case "echo serca", "echo serca (usg serca)", "usg serca", "echokardiografia":
		return "kardiolog"
	}
	var matched string
	for _, token := range strings.Fields(service) {
		word := strings.Trim(token, ".,():;-/")
		specialty := consultations[word]
		switch {
		case strings.HasSuffix(word, "logiczna"):
			specialty = strings.TrimSuffix(word, "iczna")
		case strings.HasSuffix(word, "loga"):
			specialty = strings.TrimSuffix(word, "a")
		case strings.HasSuffix(word, "log"):
			specialty = word
		}
		if specialty != "" {
			if matched != "" && matched != specialty {
				return ""
			}
			matched = specialty
		}
	}
	return matched
}

var consultations = map[string]string{
	"internistyczna": "internista", "internisty": "internista", "internista": "internista",
	"pediatryczna": "pediatra", "pediatry": "pediatra", "pediatra": "pediatra",
	"ortopedyczna": "ortopeda", "ortopedy": "ortopeda", "ortopeda": "ortopeda",
	"okulistyczna": "okulista", "okulisty": "okulista", "okulista": "okulista",
	"chirurgiczna": "chirurg", "chirurga": "chirurg", "chirurg": "chirurg",
	"psychiatryczna": "psychiatra", "psychiatry": "psychiatra", "psychiatra": "psychiatra",
	"dietetyczna": "dietetyk", "dietetyka": "dietetyk", "dietetyk": "dietetyk",
}
