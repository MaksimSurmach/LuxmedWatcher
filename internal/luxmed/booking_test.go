package luxmed

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
)

func TestBookingPortalHoldAndConfirmation(t *testing.T) {
	when := time.Now().In(warsaw).Add(25 * time.Hour).Truncate(time.Minute)
	preview, err := decodeTermsResponse(domain.Watch{CityID: 10, ServiceID: 11}, fmt.Appendf(nil,
		`{"correlationId":"fixture","termsForService":{"termsForDays":[{"day":%q,"terms":[
			{"id":9,"dateTimeFrom":%q,"dateTimeTo":%q,"scheduleId":42,"serviceId":11,"cityId":10,
			 "clinicId":12,"roomId":13,"doctor":{"id":14}}]}]}}`,
		when.Format(dateFormat), when.Format(time.RFC3339), when.Add(30*time.Minute).Format(time.RFC3339)), false)
	if err != nil || len(preview.apps) != 1 || len(preview.apps[0].BookingDetails) == 0 {
		t.Fatalf("bookable search result: %+v, %v", preview, err)
	}
	for _, tc := range []struct {
		name    string
		hold    string
		confirm string
		want    error
		paths   []string
	}{
		{"covered visit", `{"hasErrors":false,"value":{"temporaryReservationId":127,"valuations":[{"valuationType":1,"price":0}]}}`,
			`{"hasErrors":false,"value":{"reservationId":987}}`, nil, []string{lockTermURL, confirmTermURL}},
		{"lost response after confirm", `{"hasErrors":false,"value":{"temporaryReservationId":127,"valuations":[{"valuationType":1,"price":0}]}}`,
			`{"hasErrors":false,"value":null}`, ErrBookingUnknown, []string{lockTermURL, confirmTermURL}},
		{"malformed response before confirmation", "invalid", "", ErrBookingNotSent, []string{lockTermURL}},
		{"already taken", `{"hasErrors":true,"errors":[{"code":11000083}],"value":null}`,
			"", ErrSlotTaken, []string{lockTermURL}},
		{"malformed hold", `{"hasErrors":false,"value":{"temporaryReservationId":127,"askForReferral":"true","valuations":[{"valuationType":1,"price":0}]}}`,
			"", ErrBookingInPortal, []string{lockTermURL, releaseTermURL}},
		{"paid visit", `{"hasErrors":false,"value":{"temporaryReservationId":127,"valuations":[{"valuationType":2,"price":120}]}}`,
			"", ErrBookingInPortal, []string{lockTermURL, releaseTermURL}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			paths := make(chan string, 4)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paths <- r.URL.Path
				if r.Method != http.MethodPost || r.Header.Get("XSRF-TOKEN") != "synthetic" {
					t.Error("missing booking method or anti-forgery header")
				}
				switch r.URL.Path {
				case lockTermURL:
					var request bookingTerm
					if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.ScheduleID != 42 ||
						request.ServiceID != 11 || request.FacilityID != 12 || request.DoctorID != 14 ||
						!request.Date.Equal(when) || request.TimeFrom != when.Format("15:04") || request.CorrelationID != "fixture" {
						t.Errorf("hold used the wrong search payload: %+v, %v", request, err)
					}
					fmt.Fprint(w, tc.hold)
				case confirmTermURL:
					var body map[string]json.RawMessage
					if json.NewDecoder(r.Body).Decode(&body) != nil || string(body["temporaryReservationId"]) != "127" {
						t.Error("confirmation did not use the temporary reservation")
					}
					fmt.Fprint(w, tc.confirm)
				case releaseTermURL:
					if r.URL.Query().Get("reservationId") != "127" {
						t.Error("release did not use the temporary reservation")
					}
					fmt.Fprint(w, "{}")
				}
			}))
			defer server.Close()
			client := newHTTPClient(server.URL, false)
			client.xsrfToken = "synthetic"
			id, err := client.BookAppointment(t.Context(), preview.apps[0])
			close(paths)
			var got []string
			for path := range paths {
				got = append(got, path)
			}
			if !errors.Is(err, tc.want) || !slices.Equal(got, tc.paths) || (tc.want == nil && id != "987") {
				t.Fatalf("result %q, %v, paths %v", id, err, got)
			}
		})
	}
}
