package bot

import (
	"fmt"
	"strconv"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
	"github.com/maksimsurmach/luxmed-watcher/internal/domain"
	"github.com/maksimsurmach/luxmed-watcher/internal/i18n"
)

func mainKeyboard(c *i18n.Catalog, locale string) tgbotapi.InlineKeyboardMarkup {
	return tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.new_watch"), "new")),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.my_watches"), "watches"),
			tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.history"), "history"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.account"), "account"),
			tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.settings"), "settings"),
		),
	)
}

func (b *Bot) showSettings(user domain.User) {
	b.send(user, b.catalog.T(user.Locale, "settings.title")+"\n\n"+b.catalog.T(user.Locale, "settings.ratings_note"), settingsKeyboard(b.catalog, user))
}

func settingsKeyboard(c *i18n.Catalog, user domain.User) tgbotapi.InlineKeyboardMarkup {
	locale := user.Locale
	toggle := func(label, prefix string, on bool) []tgbotapi.InlineKeyboardButton {
		mark, next := "○ ", "on"
		if on {
			mark, next = "✓ ", "off"
		}
		return tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(mark+label, prefix+":"+next))
	}
	return tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.language"), "settings:language")),
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.city"), "settings:city")),
		toggle(c.T(locale, "settings.ratings"), "ratings", user.Ratings.Enabled),
		toggle(c.T(locale, "settings.source")+" · ZnanyLekarz", "znany", user.Ratings.ZnanyLekarz),
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.menu"), "menu")),
	)
}

func languageKeyboard(c *i18n.Catalog) tgbotapi.InlineKeyboardMarkup {
	return tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(c.T("pl", "language.name"), "lang:pl"),
			tgbotapi.NewInlineKeyboardButtonData(c.T("en", "language.name"), "lang:en"),
			tgbotapi.NewInlineKeyboardButtonData(c.T("ru", "language.name"), "lang:ru"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(c.T("be", "language.name"), "lang:be"),
			tgbotapi.NewInlineKeyboardButtonData(c.T("uk", "language.name"), "lang:uk"),
		),
	)
}

func cancelKeyboard(c *i18n.Catalog, locale string) tgbotapi.InlineKeyboardMarkup {
	return tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.cancel"), "cancel")),
	)
}

func doctorModeKeyboard(c *i18n.Catalog, locale string) tgbotapi.InlineKeyboardMarkup {
	return tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.any_doctor"), "doctor:any")),
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.specific_doctor"), "doctor:exact")),
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.cancel"), "cancel")),
	)
}

func timeWindowKeyboard(c *i18n.Catalog, locale string) tgbotapi.InlineKeyboardMarkup {
	return tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.any_time"), "time:any")),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.morning"), "time:morning"),
			tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.afternoon"), "time:day"),
		),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.evening"), "time:evening"),
			tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.business_hours"), "time:workday"),
		),
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.cancel"), "cancel")),
	)
}

func statusAction(action string, id, version int64) string {
	return fmt.Sprintf("watch:%s:%d:%s", action, id, strconv.FormatInt(version, 36))
}

func autoBookingButton(c *i18n.Catalog, locale string, watch domain.Watch) tgbotapi.InlineKeyboardButton {
	key := "booking.auto_off"
	if watch.AutoBook {
		key = "booking.auto_on"
	}
	return tgbotapi.NewInlineKeyboardButtonData(c.T(locale, key), statusAction("auto", watch.ID, watch.ConfigVersion))
}

func watchKeyboard(c *i18n.Catalog, locale string, watch domain.Watch) tgbotapi.InlineKeyboardMarkup {
	statusButton := tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.pause"), statusAction("pause", watch.ID, watch.ConfigVersion))
	if watch.Status == domain.WatchStatusPaused {
		statusButton = tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.resume"), statusAction("resume", watch.ID, watch.ConfigVersion))
	}
	return tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(autoBookingButton(c, locale, watch)),
		tgbotapi.NewInlineKeyboardRow(statusButton, tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.check_now"), fmt.Sprintf("watch:check:%d", watch.ID))),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.history"), fmt.Sprintf("watch:history:%d", watch.ID)),
			tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.edit_watch"), fmt.Sprintf("watch:edit:%d", watch.ID)),
			tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.delete"), fmt.Sprintf("watch:delete:%d", watch.ID)),
		),
	)
}

func cityKeyboard(cities []domain.City, prefix string, page int, hasPrevious bool, hasNext bool, c *i18n.Catalog, locale string) tgbotapi.InlineKeyboardMarkup {
	var rows [][]tgbotapi.InlineKeyboardButton
	for i := 0; i < len(cities); i += 2 {
		row := []tgbotapi.InlineKeyboardButton{
			tgbotapi.NewInlineKeyboardButtonData(cities[i].Name, fmt.Sprintf("%s%d", prefix, cities[i].ID)),
		}
		if i+1 < len(cities) {
			row = append(row, tgbotapi.NewInlineKeyboardButtonData(cities[i+1].Name, fmt.Sprintf("%s%d", prefix, cities[i+1].ID)))
		}
		rows = append(rows, row)
	}
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.search_city"), prefix+"search")))
	var nav []tgbotapi.InlineKeyboardButton
	if hasPrevious {
		nav = append(nav, tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.previous"), fmt.Sprintf("%spage:%d", prefix, page-1)))
	}
	if hasNext {
		nav = append(nav, tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.next"), fmt.Sprintf("%spage:%d", prefix, page+1)))
	}
	if len(nav) > 0 {
		rows = append(rows, nav)
	}
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.cancel"), "cancel")))
	return tgbotapi.NewInlineKeyboardMarkup(rows...)
}

func citySearchKeyboard(c *i18n.Catalog, locale string) tgbotapi.InlineKeyboardMarkup {
	return tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.cancel"), "cancel")),
	)
}

func procedureMenuKeyboard(_ []domain.Procedure, c *i18n.Catalog, locale string) tgbotapi.InlineKeyboardMarkup {
	return tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.popular_procedures"), "proc:popular")),
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.search"), "proc:search")),
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.show_all_procedures"), "proc:all")),
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.cancel"), "cancel")),
	)
}

func procedureLettersKeyboard(letters []string, c *i18n.Catalog, locale string) tgbotapi.InlineKeyboardMarkup {
	var rows [][]tgbotapi.InlineKeyboardButton

	for i := 0; i < len(letters); i += 5 {
		var row []tgbotapi.InlineKeyboardButton
		for j := i; j < len(letters) && j < i+5; j++ {
			letter := letters[j]
			row = append(row, tgbotapi.NewInlineKeyboardButtonData(letter, fmt.Sprintf("procletter:%s:0", letter)))
		}
		rows = append(rows, row)
	}

	rows = append(rows,
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.search"), "proc:search")),
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.cancel"), "cancel")),
	)

	return tgbotapi.NewInlineKeyboardMarkup(rows...)
}

func procedureResultsKeyboard(procedures []domain.Procedure, previousCallback string, nextCallback string, c *i18n.Catalog, locale string) tgbotapi.InlineKeyboardMarkup {
	var rows [][]tgbotapi.InlineKeyboardButton

	for i := 0; i < len(procedures); i += 5 {
		var row []tgbotapi.InlineKeyboardButton
		for j := i; j < len(procedures) && j < i+5; j++ {
			row = append(row, tgbotapi.NewInlineKeyboardButtonData(fmt.Sprintf("%d", j+1), fmt.Sprintf("proc:%d", procedures[j].ID)))
		}
		rows = append(rows, row)
	}

	var nav []tgbotapi.InlineKeyboardButton
	if previousCallback != "" {
		nav = append(nav, tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.previous"), previousCallback))
	}
	if nextCallback != "" {
		nav = append(nav, tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.next"), nextCallback))
	}
	if len(nav) > 0 {
		rows = append(rows, nav)
	}

	rows = append(rows,
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.popular_procedures"), "proc:popular")),
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.search"), "proc:search"),
			tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.show_all_procedures"), "proc:all"),
		),
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.cancel"), "cancel")),
	)

	return tgbotapi.NewInlineKeyboardMarkup(rows...)
}

func procedureSearchKeyboard(c *i18n.Catalog, locale string) tgbotapi.InlineKeyboardMarkup {
	return tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.show_all_procedures"), "proc:all")),
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.cancel"), "cancel")),
	)
}

func procedureListKeyboard(items []domain.Procedure, c *i18n.Catalog, locale string) tgbotapi.InlineKeyboardMarkup {
	var rows [][]tgbotapi.InlineKeyboardButton
	for _, proc := range items {
		rows = append(rows, tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(proc.Name, fmt.Sprintf("proc:%d", proc.ID))))
	}
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.search"), "proc:search")))
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.cancel"), "cancel")))
	return tgbotapi.NewInlineKeyboardMarkup(rows...)
}

func facilityMenuKeyboard(_ []domain.Facility, c *i18n.Catalog, locale string) tgbotapi.InlineKeyboardMarkup {
	return tgbotapi.NewInlineKeyboardMarkup(
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.all_places_in_city"), "fac:any")),
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.show_all_favorite_places"), "fac:favs")),
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.show_all_places"), "fac:all")),
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.cancel"), "cancel")),
	)
}

func facilityResultsKeyboard(facilities []domain.Facility, mode string, page int, previousCallback string, nextCallback string, selectedIDs []int, c *i18n.Catalog, locale string) tgbotapi.InlineKeyboardMarkup {
	var rows [][]tgbotapi.InlineKeyboardButton

	for i := 0; i < len(facilities); i += 5 {
		var row []tgbotapi.InlineKeyboardButton

		for j := i; j < len(facilities) && j < i+5; j++ {
			label := fmt.Sprintf("%d", j+1)
			if facilityIDSelected(selectedIDs, facilities[j].ID) {
				label = "✅ " + label
			}

			row = append(row, tgbotapi.NewInlineKeyboardButtonData(
				label,
				fmt.Sprintf("facsel:%s:%d:%d", mode, page, facilities[j].ID),
			))
		}

		rows = append(rows, row)
	}

	var nav []tgbotapi.InlineKeyboardButton
	if previousCallback != "" {
		nav = append(nav, tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.previous"), previousCallback))
	}
	if nextCallback != "" {
		nav = append(nav, tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.next"), nextCallback))
	}
	if len(nav) > 0 {
		rows = append(rows, nav)
	}

	rows = append(rows,
		tgbotapi.NewInlineKeyboardRow(
			tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.done"), "facdone"),
			tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.clear"), "facclear"),
		),
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.all_places_in_city"), "fac:any")),
		tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.cancel"), "cancel")),
	)

	return tgbotapi.NewInlineKeyboardMarkup(rows...)
}

func facilityListKeyboard(facilities []domain.Facility, c *i18n.Catalog, locale string) tgbotapi.InlineKeyboardMarkup {
	var rows [][]tgbotapi.InlineKeyboardButton
	for _, facility := range facilities {
		rows = append(rows, tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(facilityLabel(facility), fmt.Sprintf("fac:%d", facility.ID))))
	}
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.all_places_in_city"), "fac:any")))
	rows = append(rows, tgbotapi.NewInlineKeyboardRow(tgbotapi.NewInlineKeyboardButtonData(c.T(locale, "button.cancel"), "cancel")))
	return tgbotapi.NewInlineKeyboardMarkup(rows...)
}

func facilityLabel(facility domain.Facility) string {
	if facility.Address == "" {
		return facility.Name
	}
	return facility.Name + ", " + facility.Address
}
