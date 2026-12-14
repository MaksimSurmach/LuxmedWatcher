package bot

import (
	"cmp"
	"context"
	"fmt"
	"html"
	"slices"
	"strconv"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	"github.com/maksimsurmach/luxmed-watcher/internal/places"
	"github.com/maksimsurmach/luxmed-watcher/watcher"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
)

const (
	placeLimit       = 3                // Clinics shown and, at most, looked up per request.
	placeScanSlots   = 30               // Upcoming slots scanned to find distinct clinics.
	placeConsentTTL  = 2 * time.Minute  // A pending location request expires quickly.
	placeLookupLimit = 20 * time.Second // Bound on all address lookups of one request.
)

// Only slot IDs remain until consent. Recheck their current visibility before lookup.
type placeRequest struct {
	userID   int64
	provider string
	expires  time.Time
	slots    [placeLimit]int64
}

type clinicPlace struct {
	slotID            int64
	facility, address string
	soonest           time.Time
}

type placeResult struct {
	clinicPlace
	point    model.Point
	distance int
	found    bool
}

// parsePlacesArgs accepts "[distance] [provider]" in any order.
func parsePlacesArgs(args string) (provider string, distance, ok bool) {
	for _, field := range strings.Fields(strings.ToLower(args)) {
		switch {
		case field == "distance" && !distance:
			distance = true
		case provider == "" && (field == "osm" || field == "apple" || field == "google" || field == "waze"):
			provider = field
		default:
			return "", false, false
		}
	}
	return cmp.Or(provider, "osm"), distance, true
}

// placesCommand handles /places, /places <provider> and /places distance [provider].
func (b *Bot) placesCommand(ctx context.Context, user domain.User, msg *tgbotapi.Message) {
	if msg == nil || !privateChat(msg.Chat, msg.From) || msg.From.ID != user.TelegramUserID || user.TelegramChatID != msg.Chat.ID || !user.IsActive() {
		return
	}
	// A location must never be treated as a response to a credential prompt.
	if state := b.getFlow(user.TelegramUserID); state != nil && state.receivesCredential("") {
		b.send(user, b.catalog.T(user.Locale, "places.finish_login"), cancelKeyboard(b.catalog, user.Locale))
		return
	}
	b.placeRequests.Delete(user.TelegramUserID)
	provider, distance, ok := parsePlacesArgs(msg.CommandArguments())
	if !ok {
		b.send(user, b.catalog.T(user.Locale, "places.usage"), nil)
		return
	}
	clinics, err := b.clinicPlaces(ctx, user)
	if err != nil {
		b.send(user, b.catalog.T(user.Locale, "errors.generic"), mainKeyboard(b.catalog, user.Locale))
		return
	}
	if len(clinics) == 0 {
		b.send(user, b.catalog.T(user.Locale, "places.empty"), nil)
		return
	}
	if !distance {
		results := make([]placeResult, len(clinics))
		for i, c := range clinics {
			results[i] = placeResult{clinicPlace: c}
		}
		b.sendPlaces(user, "places.title", provider, results, nil)
		return
	}
	keyboard := tgbotapi.NewReplyKeyboard(tgbotapi.NewKeyboardButtonRow(
		tgbotapi.NewKeyboardButtonLocation(b.catalog.T(user.Locale, "places.share")),
	))
	keyboard.OneTimeKeyboard = true
	if b.send(user, b.catalog.T(user.Locale, "places.consent", len(clinics)), keyboard) {
		b.placeRequests.Store(user.TelegramUserID, placeRequest{
			userID: user.ID, provider: provider, expires: time.Now().Add(placeConsentTTL), slots: placeIDs(clinics),
		})
	}
}

// sharedLocation consumes one pending request with a single, current location.
// It returns false when the message is not an answer to /places distance.
func (b *Bot) sharedLocation(ctx context.Context, user domain.User, msg *tgbotapi.Message) bool {
	if msg == nil || msg.Location == nil || !privateChat(msg.Chat, msg.From) || msg.From.ID != user.TelegramUserID || user.TelegramChatID != msg.Chat.ID {
		return false
	}
	value, ok := b.placeRequests.LoadAndDelete(user.TelegramUserID)
	if !ok {
		return false
	}
	req, ok := value.(placeRequest)
	remove := tgbotapi.NewRemoveKeyboard(false)
	switch {
	case !ok || req.userID != user.ID || !user.IsActive():
		return true
	case time.Now().After(req.expires):
		b.send(user, b.catalog.T(user.Locale, "places.expired"), remove)
		return true
	}
	origin := model.Point{Lat: msg.Location.Latitude, Lon: msg.Location.Longitude}
	if msg.Location.LivePeriod > 0 || msg.ForwardDate != 0 ||
		msg.ForwardFrom != nil || msg.ForwardFromChat != nil || msg.Venue != nil || !origin.Valid() {
		b.send(user, b.catalog.T(user.Locale, "places.single_only"), remove)
		return true
	}
	ctx, cancel := context.WithTimeout(ctx, placeLookupLimit)
	defer cancel()
	clinics, err := b.clinicPlaces(ctx, user)
	if err != nil || placeIDs(clinics) != req.slots {
		b.send(user, b.catalog.T(user.Locale, "places.expired"), remove)
		return true
	}
	results := rankPlaces(ctx, origin, clinics, places.LookupPL)
	if ctx.Err() != nil && len(results) == 0 {
		b.send(user, b.catalog.T(user.Locale, "places.cancelled"), remove)
		return true
	}
	b.sendPlaces(user, "places.distance_title", req.provider, results, remove)
	return true
}

// cancelPlaces drops a pending request and hides the location keyboard.
func (b *Bot) cancelPlaces(user domain.User) bool {
	if _, ok := b.placeRequests.LoadAndDelete(user.TelegramUserID); !ok {
		return false
	}
	b.send(user, b.catalog.T(user.Locale, "places.cancelled"), tgbotapi.NewRemoveKeyboard(false))
	return true
}

// clinicPlaces returns distinct clinic addresses of the user's soonest available slots.
func (b *Bot) clinicPlaces(ctx context.Context, user domain.User) ([]clinicPlace, error) {
	if b.cfg.Engine == nil {
		return nil, fmt.Errorf("engine unavailable")
	}
	session, err := b.cfg.Engine.Session(ctx, "telegram", strconv.FormatInt(user.TelegramUserID, 10))
	if err != nil {
		return nil, err
	}
	page, err := session.ListSlots(ctx, watcher.SlotQuery{Limit: placeScanSlots, SkipRatings: true})
	if err != nil {
		return nil, err
	}
	var out []clinicPlace
	seen := map[string]bool{}
	for _, item := range page.Slots {
		a := model.Appointment{Address: item.Address, CityName: item.City}
		address := a.Place(nil).Address
		if address == "" || seen[address] {
			continue
		}
		seen[address] = true
		out = append(out, clinicPlace{slotID: item.ID, facility: item.Facility, address: address, soonest: item.DateTime})
		if len(out) == placeLimit {
			break
		}
	}
	return out, nil
}

func placeIDs(clinics []clinicPlace) (ids [placeLimit]int64) {
	for i, c := range clinics[:min(len(clinics), placeLimit)] {
		ids[i] = c.slotID
	}
	return ids
}

// rankPlaces looks up at most placeLimit public clinic addresses and orders
// found places by straight-line distance. Only the address is passed on.
func rankPlaces(ctx context.Context, origin model.Point, clinics []clinicPlace,
	lookup func(context.Context, string) (model.Point, error),
) []placeResult {
	results := make([]placeResult, 0, placeLimit)
	for _, c := range clinics[:min(len(clinics), placeLimit)] {
		if ctx.Err() != nil {
			break
		}
		result := placeResult{clinicPlace: c}
		if p, err := lookup(ctx, c.address); err == nil && p.Valid() {
			result.point, result.distance, result.found = p, origin.DistanceMeters(p), true
		}
		results = append(results, result)
	}
	slices.SortStableFunc(results, func(a, c placeResult) int {
		if a.found != c.found {
			if a.found {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.distance, c.distance)
	})
	return results
}

func formatDistance(meters int) string {
	if meters < 1000 {
		return fmt.Sprintf("%d m", meters)
	}
	return fmt.Sprintf("%.1f km", float64(meters)/1000)
}

func (b *Bot) sendPlaces(user domain.User, titleKey, provider string, results []placeResult, markup any) {
	lines := []string{"<b>" + html.EscapeString(b.catalog.T(user.Locale, titleKey)) + "</b>"}
	for i, r := range results {
		head := fmt.Sprintf("%d. %s", i+1, cmp.Or(r.facility, r.address))
		if titleKey == "places.distance_title" {
			if r.found {
				head += " — " + formatDistance(r.distance)
			} else {
				head += " — " + b.catalog.T(user.Locale, "places.not_found")
			}
		}
		line := html.EscapeString(truncateMessage(head, 160)) + "\n" +
			html.EscapeString(truncateMessage(r.address, 160)) + "\n" +
			html.EscapeString(b.catalog.T(user.Locale, "places.soonest", b.slotDateTime(user.Locale, r.soonest)))
		var destination *model.Point
		if r.found {
			destination = &r.point
		}
		// The link names only the clinic; the user's origin is never included.
		if link := model.MapLink(provider, destination, r.address); link != "" {
			line += "\n" + `<a href="` + html.EscapeString(link) + `">` + html.EscapeString(b.catalog.T(user.Locale, "places.map")) + "</a>"
		}
		lines = append(lines, line)
	}
	if titleKey != "places.distance_title" {
		lines = append(lines, html.EscapeString(b.catalog.T(user.Locale, "places.hint")))
	}
	msg := tgbotapi.NewMessage(user.TelegramChatID, truncateMessage(strings.Join(lines, "\n\n"), 4000))
	msg.ParseMode = tgbotapi.ModeHTML
	msg.DisableWebPagePreview = true
	if markup != nil {
		msg.ReplyMarkup = markup
	}
	if _, err := b.api.Send(msg); err != nil {
		b.logger.Warn("send Telegram places failed")
	}
}
