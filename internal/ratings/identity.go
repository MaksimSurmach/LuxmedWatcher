package ratings

import (
	"strings"
	"sync"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
)

// A public profile has no LUX MED ID. Remember conflicting IDs locally so
// opening just one of the namesakes later cannot undo the ambiguity.
type identity struct {
	name   string
	cityID int
	city   string
}

func identityOf(a domain.Appointment) identity {
	key := identity{name: doctorName(a.DoctorName), cityID: a.CityID}
	if key.cityID == 0 {
		key.city = normalize(a.CityName)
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

func (ids *identities) observe(items []domain.AppointmentHistory) {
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
	for _, item := range items {
		if item.DoctorID <= 0 {
			continue
		}
		key := identityOf(item.Appointment)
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
	items := make([]domain.AppointmentHistory, len(doctors))
	for i, d := range doctors {
		items[i].Appointment = domain.Appointment{DoctorID: d.ID, DoctorName: d.FirstName + " " + d.LastName, CityID: cityID}
	}
	s.ids.observe(items)
}

// Compare complete names before transliteration. An unknown consultation is
// insufficient evidence, even when the name and city match.
func (p profile) matches(a domain.Appointment) bool {
	if p.Name == "" || p.Name != doctorName(a.DoctorName) || p.City != normalize(a.CityName) || p.Specialty == "" || p.Score < 1 || p.Score > 5 || p.Reviews < 1 {
		return false
	}
	consultation, matched := false, false
	for _, token := range strings.Fields(normalize(a.ServiceName)) {
		word := strings.Trim(token, ".,():;-/")
		if strings.Contains(word, "konsultac") || word == "teleporada" {
			consultation = true
		}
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
			if p.Specialty != specialty {
				return false
			}
			matched = true
		}
	}
	return !consultation || matched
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
