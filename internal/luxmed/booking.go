package luxmed

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
)

const (
	lockTermURL    = "/PatientPortal/NewPortal/Reservation/LockTerm"
	confirmTermURL = "/PatientPortal/NewPortal/Reservation/Confirm"
	releaseTermURL = "/PatientPortal/NewPortal/Reservation/ReleaseTerm"
)

var (
	ErrSlotTaken       = errors.New("luxmed slot is no longer available")
	ErrBookingInPortal = errors.New("luxmed requires the patient portal")
	ErrBookingUnknown  = errors.New("luxmed booking outcome is unknown")
	ErrPortalOnlySlot  = fmt.Errorf("luxmed slot requires a portal-only step: %w", ErrBookingInPortal)
)

type bookingTerm struct {
	CityID        int          `json:"cityId"`
	CityName      string       `json:"cityName"`
	ServiceID     int          `json:"serviceVariantId"`
	ServiceName   string       `json:"serviceVariantName"`
	FacilityID    int          `json:"facilityId"`
	FacilityName  string       `json:"facilityName"`
	RoomID        int          `json:"roomId"`
	ScheduleID    int          `json:"scheduleId"`
	DoctorID      int          `json:"doctorId"`
	Doctor        portalDoctor `json:"doctor"`
	Date          time.Time    `json:"date"`
	TimeFrom      string       `json:"timeFrom"`
	TimeTo        string       `json:"timeTo"`
	CorrelationID string       `json:"correlationId,omitempty"`
}

func (term portalTerm) bookingDetails(slot domain.Appointment, correlationID string) []byte {
	if term.ScheduleID <= 0 || slot.DoctorID <= 0 || slot.FacilityID <= 0 || term.ServiceID != slot.ServiceID ||
		term.IsAdditional || term.IsImpediment || term.IsTelemedicine {
		return nil
	}
	end, err := parsePortalTime(term.DateTimeTo)
	if err != nil || !end.After(slot.DateTime) {
		return nil
	}
	details, _ := json.Marshal(bookingTerm{
		CityID: cmp.Or(term.CityID, slot.CityID), CityName: slot.CityName, ServiceID: slot.ServiceID, ServiceName: slot.ServiceName,
		FacilityID: slot.FacilityID, FacilityName: cmp.Or(slot.FacilityName, slot.Address), RoomID: term.RoomID, ScheduleID: term.ScheduleID,
		DoctorID: slot.DoctorID, Doctor: term.Doctor, Date: slot.DateTime.UTC(), TimeFrom: slot.DateTime.Format("15:04"),
		TimeTo: end.In(warsaw).Format("15:04"), CorrelationID: correlationID,
	})
	return details
}

type bookingReply struct {
	Errors   *bool `json:"hasErrors"`
	Warnings bool  `json:"hasWarnings"`
	Issues   []struct {
		Code int `json:"code"`
	} `json:"errors"
	"fmt"`
	Value json.RawMessage `json:"value"`
}

func (reply bookingReply) rejection() error {
	for _, issue := range reply.Issues {
		if issue.Code == 11000083 {
			return ErrSlotTaken
		}
	}
	return ErrBookingInPortal
}

func parsePortalTime(value string) (time.Time, error) {
	when, err := time.Parse(time.RFC3339Nano, value)
	if err == nil {
		return when, nil
	}
	return time.ParseInLocation(wallTime, value, warsaw)
}

// BookAppointment follows the portal's temporary hold and confirmation flow.
func (c *HTTPClient) BookAppointment(ctx context.Context, slot domain.Appointment) (string, error) {
	var term bookingTerm
	if json.Unmarshal(slot.BookingDetails, &term) != nil || term.ScheduleID <= 0 || !slot.DateTime.After(time.Now()) {
		return "", ErrBookingInPortal
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	// Closing the UI cannot revoke a booking that was already initiated.
	bookingCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 25*time.Second)
	defer cancel()
	hold, err := c.bookingPost(bookingCtx, lockTermURL, slot.BookingDetails)
	if err != nil {
		return "", err
	}
	var reserved struct {
		ID             json.RawMessage   `json:"temporaryReservationId"`
		AskForReferral bool              `json:"askForReferral"`
		IsStomatology  bool              `json:"isStomatology"`
		IsAlfavox      bool              `json:"isAlfavoxVideoConsultation"`
		RelatedVisits  []json.RawMessage `json:"relatedVisits"`
		Valuations     []json.RawMessage `json:"valuations"`
	}
	if hold.Errors == nil || (*hold.Errors && len(hold.Value) == 0) {
		return "", hold.rejection()
	}
	decodeErr := json.Unmarshal(hold.Value, &reserved)
	id := bookingID(reserved.ID)
	if id == "" {
		return "", hold.rejection()
	}
	release := true
	defer func() {
		if release {
			releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 6*time.Second)
			defer cancel()
			_, _ = c.request(releaseCtx, http.MethodPost, releaseTermURL+"?reservationId="+url.QueryEscape(id), []byte("{}"))
		}
	}()
	if decodeErr != nil || *hold.Errors {
		return "", hold.rejection()
	}
	if hold.Warnings || reserved.AskForReferral || reserved.IsStomatology || reserved.IsAlfavox ||
		len(reserved.RelatedVisits) != 0 || len(reserved.Valuations) != 1 || !coveredValuation(reserved.Valuations[0]) {
		return "", ErrPortalOnlySlot
	}

	body, _ := json.Marshal(map[string]any{
		"cityId": term.CityID, "serviceVariantId": term.ServiceID, "doctorId": term.DoctorID,
		"facilityId": term.FacilityID, "roomId": term.RoomID, "scheduleId": term.ScheduleID,
		"date": term.Date, "timeFrom": term.TimeFrom, "temporaryReservationId": reserved.ID,
		"executedTriageId": nil, "referralId": nil, "eReferralId": nil, "parentReservationId": nil,
		"referralRequired": false, "valuationId": nil, "valuation": reserved.Valuations[0],
	})
	release = false
	confirmed, err := c.bookingPost(bookingCtx, confirmTermURL, body)
	if err != nil {
		status, fromHTTP := errors.AsType[*HTTPError](err)
		if errors.Is(err, ErrAuthentication) || errors.Is(err, ErrBrowserBusy) || fromHTTP && status.bookingNotSent {
			release = true
			return "", err
		}
		return "", errors.Join(ErrBookingUnknown, err)
	}
	if confirmed.Errors != nil && *confirmed.Errors {
		release = true
		return "", confirmed.rejection()
	}
	var result struct {
		ID json.RawMessage `json:"reservationId"`
	}
	if confirmed.Errors == nil || json.Unmarshal(confirmed.Value, &result) != nil || bookingID(result.ID) == "" {
		return "", ErrBookingUnknown
	}
	return bookingID(result.ID), nil
}

func (c *HTTPClient) bookingPost(ctx context.Context, path string, body []byte) (bookingReply, error) {
	var reply bookingReply
	if !c.browser && c.xsrfToken == "" {
		return reply, ErrBookingInPortal
	}
	data, err := c.request(ctx, http.MethodPost, path, body)
	if status, ok := errors.AsType[*HTTPError](err); ok {
		switch {
		case status.login:
			return reply, errors.Join(ErrAuthentication, err)
		case c.browser && status.StatusCode == http.StatusConflict:
			return reply, errors.Join(ErrBrowserBusy, err)
		}
	}
	if err != nil {
		return reply, err
	}
	if json.Unmarshal(data, &reply) != nil {
		return reply, ErrResponse
	}
	return reply, nil
}

func coveredValuation(data json.RawMessage) bool {
	var value struct {
		Type     int      `json:"valuationType"`
		Price    *float64 `json:"price"`
		Referral bool     `json:"isReferralRequired"`
	}
	return json.Unmarshal(data, &value) == nil && (value.Type == 1 || value.Type == 3) &&
		value.Price != nil && *value.Price == 0 && !value.Referral
}

func bookingID(value json.RawMessage) string {
	id := strings.TrimSpace(portalID(value))
	if id == "0" || len(id) > 128 {
		return ""
	}
	return id
}

func portalID(value json.RawMessage) string {
	var id string
	if json.Unmarshal(value, &id) == nil {
		return id
	}
	var number json.Number
	if json.Unmarshal(value, &number) != nil {
		return ""
	}
	return number.String()
}
