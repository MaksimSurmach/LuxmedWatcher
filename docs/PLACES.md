# Clinic maps, distance and doctor lists

## Web and Mini App

Open an appointment time, then **Maps, distance and reviews**. Choose OpenStreetMap, Apple Maps, Google Maps or Waze. Links contain only the clinic destination. They open a third-party service when you follow them. You can use them without sharing your location or configuring a maps API key.

For distance, choose **Locate clinic with GUGiK**. The server sends only the public facility address to Poland's [GUGiK address service](https://services.gugik.gov.pl/uug/opis.html). It requires a single matching city, street and building number. If lookup fails or the result is ambiguous, address links remain available. No routing server runs in the container.

Enter your latitude and longitude in decimal degrees, e.g. `52.231915, 21.006775`, or grant one-time location access. The browser calculates approximate straight-line distance on the device. Closing the sheet clears the origin. Location access may require a secure context or be restricted by a webview. A distance does not predict travel time or change automatic booking.

The same sheet links to [RankingLekarzy](https://www.rankinglekarzy.pl/), [haloDoctor](https://www.halodoctor.pl/lekarze/lekarz/) and [Kliniki.pl](https://www.kliniki.pl/opinie/). When a doctor is identified, the sheet shows the name that will be sent to RankingLekarzy or Kliniki.pl only if you press its button. The query contains only that name. Check that the results refer to the correct person. For haloDoctor, unidentified doctors or masked names, use the directory manually. Only the separate ZnanyLekarz integration can enrich results automatically when enabled.

## Telegram

Send `/places` in a private chat, optionally followed by `osm`, `apple`, `google` or `waze`. The bot shows up to three distinct addresses from the first 30 available slots. It disables link previews.

Send `/places distance apple` to compare straight-line distances. Telegram receives your location when you share it. The bot accepts one static location within two minutes and rechecks the clinic selection before sending public addresses to GUGiK. Your coordinates are used for that calculation only. Send `/cancel` to discard the request.

## Doctor filters

Edit a search in the web dashboard or Mini App. Choose the doctor in the provider picker, then add a favorite or exclude the doctor. Repeat to build lists. Remove a doctor by pressing the chip with their name. Each watch supports a combined maximum of 100 distinct doctor IDs.

- Favorites get a star. Turn on **Only favorites** to restrict matching to the favorites list.
- Exclusions block matching, notifications and automatic booking. Restrictive filters also skip appointments with an unknown doctor ID.
- A single exact doctor and lists are mutually exclusive. Changing the city or service resets the editor's lists. Reviewed filter changes invalidate previous slots, increment the search version and disarm automatic booking. Enabling it again requires separate consent.
- The Telegram chat wizard can show list counts. Use the web or Mini App editor for changes to a search with lists.

## Integration and upgrade

The core exposes `Session.Place(ctx, slotID)`, `model.MapLink`, `model.Point.DistanceMeters` and `model.DoctorDirectories`. The dashboard accepts `POST /api/dashboard/place` with `{"ID":42}`. Add `"LookupPL":true` only after a user requests geocoding. The server checks ownership and visibility before lookup. For watch commands, a sample filter is `"DoctorRules":{"Favorites":[7,12],"Excluded":[24],"OnlyFavorites":true}`. Use an empty object to explicitly remove lists.

Stop the previous owner gracefully and back up your database before upgrading. An idle schema v3 upgrades to v4 in one transaction on SQLite and PostgreSQL. Existing searches start with empty doctor lists and retain their prior consent. If a v3 instance crashed, first use that version's explicit ownership recovery procedure after confirming the old instance has stopped, then stop it cleanly. Restoring a pre-upgrade backup is required for rollback to a v3-only release.
