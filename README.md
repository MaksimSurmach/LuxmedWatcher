# LuxmedWatcher

A self-hosted Telegram bot and Mini App for watching appointment availability in the LUX MED Patient Portal. Save a search, get a Telegram card when a matching time appears, and manage your searches and visits from your phone.

- Filter by city, service, dates, hours, doctor or clinic.
- Request a booking from a slot card. The app shows a visit as confirmed after LUX MED confirms it. Some visits must be completed in the patient portal.
- Turn on auto-booking for a search. After a confirmed booking, the watcher pauses that search and schedules Telegram reminders 24 hours and 2 hours before the visit, when those times are still ahead.
- Use the app in English, Polish, Russian, Ukrainian or Belarusian.

<img src="docs/images/found-slots.png" alt="Mini App with available appointment slots" width="240"> <img src="docs/images/confirmed-visit.png" alt="Confirmed visit card with its reminder button" width="240"> <img src="docs/images/saved-searches.png" alt="Saved searches with status and auto-booking controls" width="240">

*Screenshots from the local demo with fictional appointment data.*

## Try the demo

Run this from the repository root with Python 3.11 or later.

```sh
python3 tools/miniapp/preview/server.py
```

Open [the booking demo](http://127.0.0.1:8765/?scenario=booking&lang=en). Select a slot, press **Confirm booking**, and try the reminder toggle. The 08:30 slot demonstrates the taken state. The demo runs locally without a Telegram bot, a LUX MED account or a database.

## Self-host

The full setup uses Docker Compose, your own Telegram bot and an HTTPS hostname for the Mini App.

```sh
git clone https://github.com/MaksimSurmach/LuxmedWatcher.git
cd LuxmedWatcher
cp .env.example .env
chmod 600 .env
```

Follow the [self-hosting guide](docs/SELF_HOSTING.md) to fill in `.env`, start the services and connect your account. It also covers a bot-only setup, PostgreSQL and backups.

- [Using the bot and Mini App](docs/TELEGRAM_UX.md)
- [Advanced Mini App deployment and private control API](deploy/miniapp/README.md)
- [Development and tests](CONTRIBUTING.md)
- [Security and reporting](SECURITY.md)

## License

[MIT](LICENSE). The bundled Azeret Mono font is distributed under the [SIL Open Font License](tools/miniapp/web/fonts/OFL.txt).

LuxmedWatcher is an independent project. It uses your existing LUX MED account and Telegram bot. [Third-party notices](THIRD_PARTY_NOTICES.md)
