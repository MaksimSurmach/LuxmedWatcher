package places

import (
	"net/url"
	"strings"
	"testing"

	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

func TestResolvePublicClinicWithoutSendingOrigin(t *testing.T) {
	const result = `{"results":{"1":{"city":"Warszawa","street":"ulica Puławska","number":"15","x":"21.021491","y":"52.210454"}}}`
	appointment := model.Appointment{Address: "ul. Puławska 15", CityName: "Warszawa", DoctorName: "private", ServiceName: "private"}
	point, err := decode(appointment.Place(nil).Address, strings.NewReader(result))
	if err != nil {
		t.Fatal(err)
	}
	origin := model.Point{Lat: 52.231915, Lon: 21.006775}
	if m := origin.DistanceMeters(point); m < 2570 || m > 2610 {
		t.Fatalf("distance %d", m)
	}
	for name, link := range appointment.Place(&point).Maps {
		if !strings.HasPrefix(link, "https://") || strings.Contains(link, "private") || strings.Contains(link, "52.231915") {
			t.Fatalf("invalid %s link", name)
		}
	}
	appointment.DoctorID, appointment.DoctorName = 7, "Anna Żuk"
	for provider, link := range appointment.Place(&point).Directories {
		parsed, err := url.Parse(link)
		if err != nil {
			t.Fatal(err)
		}
		if provider == "haloDoctor" {
			if parsed.RawQuery != "" {
				t.Fatal("unexpected query on directory")
			}
		} else if len(parsed.Query()) != 1 || parsed.Query().Get("q") != appointment.DoctorName {
			t.Fatalf("unexpected %s query", provider)
		}
	}
	for _, address := range []string{"Warszawa, Puławska 155", "Kraków, Puławska 15", "Warszawa, Puławska"} {
		if _, err := decode(address, strings.NewReader(result)); err == nil {
			t.Fatal("accepted approximate address")
		}
	}
}
