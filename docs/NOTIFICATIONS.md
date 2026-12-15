# Personal notifications and calendars

All channels are optional. Watcher uses the existing delivery queue and one service. No broker, additional container or public callback is required. The [signed webhook](../adapters/webhook/README.md) remains available separately.

## Choose a channel

1. Configure any required server settings below. Keep credentials outside version control and restart the service after changing operator configuration.
2. Sign in to **Web → Notifications** with the corresponding Watcher account. Connect each desired channel explicitly. The [local CLI](CLI.md) can also enroll configured destinations for its owner. Web Push requires the browser permission prompt. Telegram Mini App sessions cannot register recipients.
3. Choose event types per destination. They start enabled for new destinations. Disconnecting invalidates queued messages. Reconnecting the same target preserves prior event preferences.

The device and mailbox receive a generic update. Chat notices can include the update type and available slot count. Choose private recipients. The existence and timing of a notification can itself be sensitive. Messages already delivered cannot be recalled.

## Web Push

Use a supported browser over HTTPS or loopback. Grant notification permission only on a trusted device. Generate a dedicated P-256 key once, then mount it read-only for the Watcher process.

```sh
umask 077
openssl genpkey -algorithm EC -pkeyopt ec_paramgen_curve:prime256v1 -out watcher-push.pem
```

```dotenv
WATCHER_PUSH_CONTACT=operator@example.org
WATCHER_PUSH_KEY_FILE=/run/secrets/watcher-push.pem
```

The contact is the operator's email for the browser push service. A PKCS#8 private key stays on the server. Watcher sends the public key to the authenticated dashboard. Clicking **Enable notifications on this device** registers a service worker, requests browser consent and stores the encrypted subscription linked to the current identity. The browser vendor receives an encrypted message with a two-minute lifetime. The worker opens `/app` and does not cache private pages.

Allowed HTTPS push hosts are `fcm.googleapis.com`, `updates.push.services.mozilla.com` and `web.push.apple.com`. Other hosts and redirects are refused. Browser support varies. Signing out of the web dashboard does not revoke a subscription. Disconnect the device before sharing it. Disconnecting removes the subscription from Watcher. If local browser storage was cleared or the device was disconnected remotely, also revoke site notifications in that browser. An HTTP 410 response retires only the subscription used for that send. If the browser loses its subscription, the connection button reappears. After replacing the server key, disconnect the old device and resubscribe. A rejected push is not automatically retried. A decryption failure retains the encrypted subscription for recovery. Check the original master key before reconnecting.

## Operator-verified destinations

Set `WATCHER_RECIPIENTS` to a JSON array with one pre-verified address per issuer, subject and channel. Use the actual OIDC issuer and subject for a federated account. The dedicated local owner uses `watcher:local` and `owner`. The user can opt in only to channels offered to that login. No user-supplied webhook, email or room is accepted through this API.

```dotenv
WATCHER_SMTP_SERVER=smtp.example.org:587
WATCHER_SMTP_FROM=watcher@example.org
WATCHER_RECIPIENTS='[{"issuer":"watcher:local","subject":"owner","channel":"email","address":"owner@example.org"},{"issuer":"watcher:local","subject":"owner","channel":"ntfy","url":"https://push.example.org/private-topic"}]'
```

For authenticated SMTP set both `WATCHER_SMTP_USERNAME` and `WATCHER_SMTP_PASSWORD`. Port 465 uses implicit TLS. Other ports require STARTTLS before any authentication or message. Use a valid server certificate and plain mailbox addresses without display names.

| channel | Target fields in addition to issuer and subject |
| --- | --- |
| email | address of the pre-verified recipient |
| discord, slack | url containing the full private incoming webhook |
| homeassistant | url of an existing Home Assistant webhook automation |
| matrix | url of the homeserver, token and room ID such as `!room:server`. Choose a private room that permits unencrypted bot messages. |
| ntfy | url of the private topic and optional token |
| gotify | url of the server and application token |

Use HTTPS. HTTP is allowed for chat services on loopback only. Keep URLs, tokens and room IDs private. Replacing or removing a target invalidates pending deliveries to the old configuration at next startup. Reconnect after replacement, including a change to the recipient token.

## Calendar

In **Visits**, select **Add to calendar (.ics)** on a confirmed visit. The browser creates a private iCalendar file with the exact UTC start, service, doctor and location. No duration is guessed. Treat the downloaded file as sensitive. Importing it into a shared or cloud calendar discloses its contents to that provider. This is a one-time export. Later changes on the patient portal do not update a previously downloaded file.
