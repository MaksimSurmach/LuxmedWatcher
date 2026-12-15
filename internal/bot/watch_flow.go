package bot

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	"github.com/maksimsurmach/luxmed-watcher/watcher/model"
	"github.com/maksimsurmach/luxmed-watcher/watcher/watches"
)

func allowsFlowCallback(state *flow, data string) bool {
	kind := flowNone
	settingsCity := false
	if state != nil {
		kind, settingsCity = state.Kind, state.CitySettings
	}
	switch {
	case strings.HasPrefix(data, "back:"):
		return state != nil && data == "back:"+string(state.Kind)
	case strings.HasPrefix(data, "prefcity:"):
		return (kind == flowWatchCity || kind == flowCitySearch) && settingsCity
	case strings.HasPrefix(data, "city:"):
		return (kind == flowWatchCity || kind == flowCitySearch) && !settingsCity
	case strings.HasPrefix(data, "proc:") || strings.HasPrefix(data, "procletter:") || strings.HasPrefix(data, "procsearchpage:"):
		return kind == flowWatchService || kind == flowWatchSearch
	case strings.HasPrefix(data, "doctor:"):
		return kind == flowWatchDoctor || kind == flowDoctorSearch
	case strings.HasPrefix(data, "fac"):
		return kind == flowWatchFacility
	case strings.HasPrefix(data, "date:"):
		return kind == flowWatchDate
	case strings.HasPrefix(data, "time:"):
		return kind == flowWatchTime
	case strings.HasPrefix(data, "days:"):
		return kind == flowWatchDays
	case strings.HasPrefix(data, "interval:"):
		return kind == flowWatchInterval
	case strings.HasPrefix(data, "confirm:"):
		return kind == flowWatchConfirm
	default:
		return true
	}
}

func (b *Bot) handleDoctorChoice(ctx context.Context, user domain.User, state *flow, choice string) {
	if choice == "any" {
		state.Watch.DoctorMode, state.Watch.DoctorID, state.Watch.DoctorName = domain.DoctorModeAny, nil, ""
		b.showFacilityMenu(ctx, user, state)
		return
	}
	if choice == "exact" {
		if state.Doctors == nil {
			directory, err := b.directory(user).Providers(ctx, state.Watch.CityID, state.Watch.ServiceID)
			state.Doctors = directory.Doctors
			if err != nil {
				b.sendWatchStep(user, b.catalog.T(user.Locale, "errors.generic"), doctorModeKeyboard(b.catalog, user.Locale))
				return
			}
		}
		if user.Ratings.UsesZnanyLekarz() {
			b.cfg.Ratings.ObserveDirectory(state.Watch.CityID, state.Doctors)
		}
		state.Kind = flowDoctorSearch
		b.showDoctorResults(user, state, "")
		return
	}
	id, err := strconv.Atoi(choice)
	if err != nil || id <= 0 || state.Kind != flowDoctorSearch {
		return
	}
	for _, doctor := range state.Doctors {
		if doctor.ID == id {
			state.Watch.DoctorMode, state.Watch.DoctorID, state.Watch.DoctorName = domain.DoctorModeExact, &id, doctor.DisplayName()
			b.showFacilityMenu(ctx, user, state)
			return
		}
	}
}

func (b *Bot) showDoctorResults(user domain.User, state *flow, query string) {
	var rows [][]tgbotapi.InlineKeyboardButton
	query = strings.ToLower(strings.TrimSpace(query))
	for _, doctor := range state.Doctors {
		name := strings.TrimSpace(doctor.DisplayName())
		if doctor.ID <= 0 || name == "" || !strings.Contains(strings.ToLower(name), query) {
			continue
		}
		rows = append(rows, tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(truncateMessage(name, 64), fmt.Sprintf("doctor:%d", doctor.ID))))
		if len(rows) == 8 {
			break
		}
	}
	key := "flow.watch.doctor_exact"
	if len(rows) == 0 {
		key = "flow.watch.doctor_not_found"
	}
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData(b.catalog.T(user.Locale, "button.any_doctor"), "doctor:any"),
		tgbotapi.NewInlineKeyboardButtonData(b.catalog.T(user.Locale, "button.cancel"), "cancel"),
	))
	b.sendWatchStep(user, b.catalog.T(user.Locale, key), tgbotapi.NewInlineKeyboardMarkup(rows...))
}

func (b *Bot) showDateStep(user domain.User, state *flow) {
	state.Kind = flowWatchDate
	b.setFlow(user.TelegramUserID, state)
	var choices []tgbotapi.InlineKeyboardButton
	for _, days := range []int{7, 14, 30} {
		choices = append(choices, tgbotapi.NewInlineKeyboardButtonData(b.catalog.T(user.Locale, "button.next_days", days), fmt.Sprintf("date:%d", days)))
	}
	b.sendWatchStep(user, b.catalog.T(user.Locale, "flow.watch.date"), tgbotapi.NewInlineKeyboardMarkup(
		choices, tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(b.catalog.T(user.Locale, "button.cancel"), "cancel")),
	))
}

func (b *Bot) handleWatchDate(user domain.User, state *flow, input string) {
	if n, err := strconv.Atoi(input); err == nil && n >= 1 && n <= 90 {
		state.Watch.NextDays, state.Watch.DateFrom, state.Watch.DateTo = n, nil, nil
		b.showTimeStep(user, state)
		return
	}
	start, end, ok := parseWatchDates(input, time.Now())
	if !ok {
		b.showDateStep(user, state)
		return
	}
	state.Watch.NextDays, state.Watch.DateFrom, state.Watch.DateTo = 0, &start, &end
	b.showTimeStep(user, state)
}

func parseWatchDates(input string, now time.Time) (time.Time, time.Time, bool) {
	fields := strings.Fields(input)
	if len(fields) != 2 {
		return time.Time{}, time.Time{}, false
	}
	location := model.Location()
	start, startErr := time.ParseInLocation(time.DateOnly, fields[0], location)
	end, endErr := time.ParseInLocation(time.DateOnly, fields[1], location)
	now = now.In(location)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, location)
	return start, end, startErr == nil && endErr == nil && !start.Before(today) && !end.Before(start) && !end.After(today.AddDate(0, 0, 90))
}

func (b *Bot) showDaysStep(user domain.User, state *flow) {
	state.Kind = flowWatchDays
	b.sendWatchStep(user, b.catalog.T(user.Locale, "flow.watch.days"), tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(b.catalog.T(user.Locale, "button.any_day"), "days:any"),
			tgbotapi.NewInlineKeyboardButtonData(b.catalog.T(user.Locale, "button.weekdays"), "days:weekdays"),
			tgbotapi.NewInlineKeyboardButtonData(b.catalog.T(user.Locale, "button.weekend"), "days:weekend"),
		),
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(b.catalog.T(user.Locale, "button.cancel"), "cancel")),
	))
}

func (b *Bot) selectWatchDays(user domain.User, state *flow, input string) {
	input = strings.TrimSpace(input)
	switch input {
	case "any":
		if len(state.Watch.TimeWindows) > 0 {
			window := state.Watch.TimeWindows[0]
			window.Weekday = 0
			state.Watch.TimeWindows = []domain.TimeWindow{window}
		}
		b.showIntervalStep(user, state)
		return
	case "weekdays":
		input = "1,2,3,4,5"
	case "weekend":
		input = "6,7"
	}
	window := domain.TimeWindow{From: "00:00", To: "23:59"}
	if len(state.Watch.TimeWindows) > 0 {
		window = state.Watch.TimeWindows[0]
	}
	var windows []domain.TimeWindow
	for _, token := range strings.Split(input, ",") {
		day, err := strconv.Atoi(strings.TrimSpace(token))
		if err != nil || day < 1 || day > 7 || slices.ContainsFunc(windows, func(w domain.TimeWindow) bool { return w.Weekday == day }) {
			b.showDaysStep(user, state)
			return
		}
		window.Weekday = day
		windows = append(windows, window)
	}
	slices.SortFunc(windows, func(a, b domain.TimeWindow) int { return a.Weekday - b.Weekday })
	state.Watch.TimeWindows = windows
	b.showIntervalStep(user, state)
}

func (b *Bot) showIntervalStep(user domain.User, state *flow) {
	state.Kind = flowWatchInterval
	interval := max(b.cfg.DefaultInterval, b.cfg.MinimumInterval, time.Minute)
	var choices []tgbotapi.InlineKeyboardButton
	for _, minutes := range []int{2, 3, 5, 10} {
		if time.Duration(minutes)*time.Minute >= b.cfg.MinimumInterval {
			choices = append(choices, tgbotapi.NewInlineKeyboardButtonData(b.catalog.T(user.Locale, "button.interval_minutes", minutes), fmt.Sprintf("interval:%d", minutes)))
		}
	}
	rows := [][]tgbotapi.InlineKeyboardButton{
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(b.catalog.T(user.Locale, "button.interval_default", b.intervalText(user.Locale, intervalSeconds(interval))), "interval:default")),
	}
	if len(choices) > 0 {
		rows = append(rows, choices)
	}
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(b.catalog.T(user.Locale, "button.cancel"), "cancel")))
	b.sendWatchStep(user, b.catalog.T(user.Locale, "flow.watch.interval", b.intervalText(user.Locale, intervalSeconds(b.cfg.MinimumInterval))), tgbotapi.NewInlineKeyboardMarkup(rows...))
}

func (b *Bot) previewWatch(ctx context.Context, user domain.User, state *flow, interval time.Duration) {
	if interval < b.cfg.MinimumInterval {
		b.showIntervalStep(user, state)
		return
	}
	state.Watch.CheckIntervalSeconds = intervalSeconds(max(time.Minute, interval))
	state.Watch.Name = state.Watch.ServiceName + " · " + state.Watch.CityName
	state.Kind, state.Confirmation = flowWatchConfirm, randomCode()
	summary := b.watchSummary(user, state.Watch)
	rows := [][]tgbotapi.InlineKeyboardButton{tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData(b.catalog.T(user.Locale, "button.confirm_watch"), "confirm:"+state.Confirmation),
		tgbotapi.NewInlineKeyboardButtonData(b.catalog.T(user.Locale, "button.cancel"), "cancel"),
	)}
	if rating := b.cfg.Ratings.ForWatch(ctx, user, state.Watch); rating != nil {
		rows = append([][]tgbotapi.InlineKeyboardButton{ratingButton(rating)}, rows...)
	}
	b.sendWatchStep(user, summary, tgbotapi.NewInlineKeyboardMarkup(rows...))
}

func displayIDs(ids []int) string {
	names := make([]string, len(ids))
	for i, id := range ids {
		names[i] = "#" + strconv.Itoa(id)
	}
	return strings.Join(names, ", ")
}

func (b *Bot) watchSummary(user domain.User, watch domain.Watch) string {
	tr := func(key string, args ...any) string { return b.catalog.T(user.Locale, key, args...) }
	doctor := watch.DoctorName
	rules := watch.DoctorRules
	if rules.Active() {
		var labels []string
		if !rules.OnlyFavorites {
			labels = append(labels, tr("button.any_doctor"))
		}
		if len(rules.Favorites) > 0 {
			key := "places.favorites"
			if rules.OnlyFavorites {
				key = "places.only"
			}
			labels = append(labels, tr(key, len(rules.Favorites))+" "+displayIDs(rules.Favorites))
		}
		if len(rules.Excluded) > 0 {
			labels = append(labels, tr("places.excluded", len(rules.Excluded))+" "+displayIDs(rules.Excluded))
		}
		doctor = strings.Join(labels, ", ")
	}
	if doctor == "" && watch.DoctorID != nil {
		doctor = "#" + strconv.Itoa(*watch.DoctorID)
	}
	if doctor == "" {
		doctor = tr("button.any_doctor")
	}
	facilities := strings.Join(watch.FacilityNames, ", ")
	if len(watch.FacilityIDs) > 0 && (len(watch.FacilityNames) != len(watch.FacilityIDs) ||
		slices.Contains(watch.FacilityNames, "") || truncateMessage(facilities, 400) != facilities) {
		facilities = displayIDs(watch.FacilityIDs)
	}
	if facilities == "" {
		facilities = tr("button.all_places_in_city")
	}
	dates := tr("button.next_days", watch.NextDays)
	if watch.DateFrom != nil && watch.DateTo != nil {
		dates = appointmentDate(user.Locale, *watch.DateFrom) + " – " + appointmentDate(user.Locale, *watch.DateTo)
	}
	hours, days := tr("button.any_time"), tr("button.any_day")
	if len(watch.TimeWindows) > 0 {
		window := watch.TimeWindows[0]
		if window.From != "00:00" || window.To != "23:59" {
			hours = window.From + "–" + window.To
		}
		if window.Weekday != 0 {
			weekdays := strings.Split(tr("calendar.weekdays"), ",")
			var names, periods []string
			for _, window := range watch.TimeWindows {
				if window.Weekday > 0 && window.Weekday <= len(weekdays) {
					names = append(names, weekdays[window.Weekday-1])
					periods = append(periods, weekdays[window.Weekday-1]+" "+window.From+"–"+window.To)
				}
			}
			days = strings.Join(names, ", ")
			if slices.ContainsFunc(watch.TimeWindows, func(w domain.TimeWindow) bool { return w.From != window.From || w.To != window.To }) {
				hours = strings.Join(periods, ", ")
			}
		}
	}
	return tr("flow.watch.preview", watch.ServiceName, watch.CityName, doctor, facilities, dates, days, hours, b.intervalText(user.Locale, watch.CheckIntervalSeconds))
}

func (b *Bot) watchService() watches.Service {
	return watches.Service{Store: b.db, CheckAccount: b.checkWatchAccount, MinimumInterval: b.cfg.MinimumInterval}
}

func (b *Bot) finishWatch(ctx context.Context, user domain.User, token string) {
	state := b.getFlow(user.TelegramUserID)
	if state == nil || state.Kind != flowWatchConfirm || token == "" || token != state.Confirmation {
		return
	}
	watch := state.Watch
	if watch.UserID != user.ID || watch.CityID <= 0 || watch.ServiceID <= 0 {
		b.send(user, b.catalog.T(user.Locale, "errors.generic"), nil)
		return
	}
	if err := b.checkWatchAccount(ctx, user); err != nil {
		key := accountCheckMessage(err)
		markup := b.withAccountRecovery(user, key, mainKeyboard(b.catalog, user.Locale))
		b.sendWatchStep(user, b.catalog.T(user.Locale, key), markup)
		return
	}
	service := b.watchService()
	watch.AutoBook = false
	key := "flow.watch.created"
	var err error
	if watch.ID == 0 {
		watch.ID, err = service.Create(ctx, user, watch)
	} else {
		key = "flow.watch.updated"
		err = service.UpdateFilters(ctx, user, watch)
	}
	if err != nil {
		b.send(user, b.catalog.T(user.Locale, "errors.generic"), nil)
		return
	}
	b.clearFlow(user.TelegramUserID)
	watch.ConfigVersion++
	markup := mainKeyboard(b.catalog, user.Locale)
	markup.InlineKeyboard = append([][]tgbotapi.InlineKeyboardButton{{autoBookingButton(b.catalog, user.Locale, watch)}}, markup.InlineKeyboard...)
	b.send(user, b.catalog.T(user.Locale, key), markup)
}

// Only this private chat can confirm the saved version shown in the prompt.
func (b *Bot) confirmAutoBooking(user domain.User, watch domain.Watch) {
	summary := b.watchSummary(user, watch)
	text := summary + "\n\n" + b.catalog.T(user.Locale, "booking.auto_note")
	if len(truncateMessage(text, 4000)) != len(text) {
		b.send(user, b.catalog.T(user.Locale, "errors.generic"), nil)
		return
	}
	callback := statusAction("enable", watch.ID, watch.ConfigVersion) + "." + randomCode()[:12]
	if b.send(user, text, tgbotapi.NewInlineKeyboardMarkup(tgbotapi.NewInlineKeyboardRow(
		tgbotapi.NewInlineKeyboardButtonData(b.catalog.T(user.Locale, "booking.auto_confirm"), callback),
		tgbotapi.NewInlineKeyboardButtonData(b.catalog.T(user.Locale, "button.cancel"), "cancel"),
	))) {
		b.autoPrompts.Store(user.TelegramUserID, callback)
	}
}

func (b *Bot) editWatch(ctx context.Context, user domain.User, watch domain.Watch) {
	// The single-doctor chat wizard cannot edit a list without losing restrictions.
	if watches.CheckEdit(watch, watch.ConfigVersion, nil) != nil {
		b.send(user, b.catalog.T(user.Locale, "places.edit_lists"), mainKeyboard(b.catalog, user.Locale))
		return
	}
	watch.AutoBook = false
	state := &flow{Kind: flowWatchCity, Watch: watch}
	b.setFlow(user.TelegramUserID, state)
	b.showCityPicker(ctx, user, false, 0)
}

func (b *Bot) sendWatchStep(user domain.User, text string, markup tgbotapi.InlineKeyboardMarkup) {
	text, markup = b.watchStepContent(user, text, markup)
	b.sendWatchMessage(user, text, markup)
}

func (b *Bot) sendWatchMessage(user domain.User, text string, markup tgbotapi.InlineKeyboardMarkup) {
	if messageID, ok := b.sendMessage(user, text, markup); ok {
		if state := b.getFlow(user.TelegramUserID); state != nil {
			state.lastWatchMessageID = messageID
		}
	}
}

type watchPageMessageKey struct{}

func isWatchPageAction(data string) bool {
	for _, prefix := range []string{"city:page:", "prefcity:page:", "procletter:", "procsearchpage:", "facpage:", "facsel:"} {
		if strings.HasPrefix(data, prefix) {
			return true
		}
	}
	return data == "facclear"
}

func (b *Bot) sendWatchPage(ctx context.Context, user domain.User, text string, markup tgbotapi.InlineKeyboardMarkup) {
	text, markup = b.watchStepContent(user, text, markup)
	if messageID, ok := ctx.Value(watchPageMessageKey{}).(int); ok {
		edit := tgbotapi.NewEditMessageTextAndMarkup(user.TelegramChatID, messageID, truncateMessage(text, 4000), markup)
		_, err := b.api.Request(edit)
		if err == nil || strings.Contains(err.Error(), "message is not modified") {
			return
		}
	}
	b.sendWatchMessage(user, text, markup)
}

func (b *Bot) watchStepContent(user domain.User, text string, markup tgbotapi.InlineKeyboardMarkup) (string, tgbotapi.InlineKeyboardMarkup) {
	state := b.getFlow(user.TelegramUserID)
	if state != nil {
		var step int
		switch state.Kind {
		case flowWatchCity, flowCitySearch:
			step = 1
		case flowWatchService, flowWatchSearch:
			step = 2
		case flowWatchDoctor, flowDoctorSearch:
			step = 3
		case flowWatchFacility:
			step = 4
		case flowWatchDate:
			step = 5
		case flowWatchTime:
			step = 6
		case flowWatchDays:
			step = 7
		case flowWatchInterval:
			step = 8
		case flowWatchConfirm:
			step = 9
		}
		if step > 1 || state.Kind == flowCitySearch {
			markup.InlineKeyboard = append(markup.InlineKeyboard, tgbotapi.NewInlineKeyboardRow(
				tgbotapi.NewInlineKeyboardButtonData(b.catalog.T(user.Locale, "button.back"), "back:"+string(state.Kind)),
			))
		}
		if step > 0 && !state.CitySettings {
			text = b.catalog.T(user.Locale, "flow.watch.step", step) + "\n\n" + text
		}
	}
	return text, markup
}

func (b *Bot) backWatch(ctx context.Context, user domain.User, from string) {
	state := b.getFlow(user.TelegramUserID)
	if state == nil || string(state.Kind) != from {
		return
	}
	switch state.Kind {
	case flowCitySearch, flowWatchService:
		state.Kind = flowWatchCity
		b.showCityPicker(ctx, user, state.CitySettings, 0)
	case flowWatchSearch, flowWatchDoctor:
		b.showProcedureMenu(user, state)
	case flowDoctorSearch, flowWatchFacility:
		state.Kind = flowWatchDoctor
		b.sendWatchStep(user, b.catalog.T(user.Locale, "flow.watch.doctor"), doctorModeKeyboard(b.catalog, user.Locale))
	case flowWatchDate:
		b.showFacilityMenu(ctx, user, state)
	case flowWatchTime:
		b.showDateStep(user, state)
	case flowWatchDays:
		b.showTimeStep(user, state)
	case flowWatchInterval:
		b.showDaysStep(user, state)
	case flowWatchConfirm:
		b.showIntervalStep(user, state)
	}
}
