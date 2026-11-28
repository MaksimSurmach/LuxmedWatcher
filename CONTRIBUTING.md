# Contributing

For bug reports, include the commit or version, your setup, and the expected and actual result. Use synthetic examples for appointment data and screenshots.

## Local development

Use the Go version in [go.mod](go.mod). The optional browser worker tests use Node.js 22 or later and Google Chrome. The [Mini App demo](README.md#try-the-demo) runs with Python and serves the same web assets as the gateway.

```sh
go test -race ./...
go vet ./...
npm ci --prefix tools/browser-session
npm test --prefix tools/browser-session
```

The browser tests keep Chromium’s sandbox enabled. On Linux, allow the Playwright Chromium binary to create user namespaces if your distribution restricts them. [Chromium sandbox setup](https://chromium.googlesource.com/chromium/src/+/main/docs/security/apparmor-userns-restrictions.md)

Set `TEST_DATABASE_URL` to a disposable PostgreSQL database to run the storage tests against PostgreSQL as well as SQLite. The test role needs permission to create schemas in that database. The tests create and remove isolated schemas.

| Path | Code |
| --- | --- |
| `internal/bot`, `internal/scheduler` | Telegram commands, slot notifications, scheduled searches and booking |
| `internal/luxmed`, `tools/browser-session` | Portal client, browser sessions and provider responses |
| `internal/storage` | SQLite and PostgreSQL, schema and stored searches and bookings |
| `internal/miniapp`, `tools/miniapp/web` | Mini App API, gateway and browser UI |
| `internal/i18n` | Bot and Mini App translations |

For UI changes, include a screenshot from the local demo. For portal changes, use sanitized response fixtures and document what the fixture covers. Portal session data, live booking confirmations and patient information belong outside issues, patches and screenshots. Report security findings using the [security policy](SECURITY.md).
