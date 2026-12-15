package model

import (
	"math"
	"net/url"
	"strconv"
	"strings"
)

// Point holds latitude and longitude in decimal degrees (WGS84).
type Point struct{ Lat, Lon float64 }

func (p Point) Valid() bool {
	return math.Abs(p.Lat) <= 90 && math.Abs(p.Lon) <= 180
}

// DistanceMeters estimates straight-line distance on a sphere. Invalid coordinates return -1.
func (p Point) DistanceMeters(other Point) int {
	if !p.Valid() || !other.Valid() {
		return -1
	}
	const rad = math.Pi / 180
	dLat, dLon := math.Sin((p.Lat-other.Lat)*rad/2), math.Sin((p.Lon-other.Lon)*rad/2)
	h := dLat*dLat + math.Cos(p.Lat*rad)*math.Cos(other.Lat*rad)*dLon*dLon
	return int(math.Round(12742000 * math.Asin(math.Sqrt(min(1, h)))))
}

// MapLink builds a destination-only link without contacting a map service.
func MapLink(provider string, destination *Point, address string) string {
	query := strings.TrimSpace(address)
	if destination != nil && destination.Valid() {
		lat, lon := strconv.FormatFloat(destination.Lat, 'f', 6, 64), strconv.FormatFloat(destination.Lon, 'f', 6, 64)
		query = lat + "," + lon
		if provider == "osm" {
			return "https://www.openstreetmap.org/?mlat=" + lat + "&mlon=" + lon + "#map=17/" + lat + "/" + lon
		}
		if provider == "waze" {
			return "https://waze.com/ul?ll=" + url.QueryEscape(query) + "&zoom=17"
		}
		if provider == "apple" {
			return "https://maps.apple.com/?ll=" + url.QueryEscape(query) + "&q=" + url.QueryEscape(address)
		}
	}
	if query == "" {
		return ""
	}
	escaped := url.QueryEscape(query)
	switch provider {
	case "osm":
		return "https://www.openstreetmap.org/search?query=" + escaped
	case "apple":
		return "https://maps.apple.com/search?query=" + escaped
	case "google":
		return "https://www.google.com/maps/search/?api=1&query=" + escaped
	case "waze":
		return "https://waze.com/ul?q=" + escaped
	}
	return ""
}

// DoctorDirectories returns external destinations without disclosing patient or doctor details.
func DoctorDirectories() map[string]string {
	return map[string]string{
		"RankingLekarzy": "https://www.rankinglekarzy.pl/",
		"haloDoctor":     "https://www.halodoctor.pl/lekarze/lekarz/",
		"Kliniki.pl":     "https://www.kliniki.pl/opinie/",
	}
}

// Place exposes only public facility details from a visible slot.
type Place struct {
	Address     string
	Maps        map[string]string
	Directories map[string]string
	Destination *Point `json:",omitempty"`
}

func (a Appointment) Place(destination *Point) Place {
	address := strings.TrimSpace(a.Address)
	if address != "" && a.CityName != "" && !strings.Contains(strings.ToLower(address), strings.ToLower(a.CityName)) {
		address = a.CityName + ", " + address
	}
	p := Place{Address: address, Maps: map[string]string{}, Directories: DoctorDirectories(), Destination: destination}
	// Only the explicitly opened directory receives the displayed doctor's name.
	// Unknown doctors and masked entries keep generic directory links.
	if name := strings.TrimSpace(a.DoctorName); a.DoctorID > 0 && len(strings.Fields(name)) > 1 && len(name) <= 160 && !strings.ContainsAny(name, "*\r\n") {
		p.Directories["RankingLekarzy"] = "https://www.rankinglekarzy.pl/lekarze/?q=" + url.QueryEscape(name)
		p.Directories["Kliniki.pl"] = "https://www.kliniki.pl/opinie/?q=" + url.QueryEscape(name)
	}
	if address != "" {
		for _, provider := range []string{"osm", "apple", "google", "waze"} {
			p.Maps[provider] = MapLink(provider, destination, address)
		}
	}
	return p
}
