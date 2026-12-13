# Signed webhook delivery

Set both environment variables on the Watcher process to register the optional
`webhook/default` route. Leave both unset to disable it.

| Variable | Required value |
| --- | --- |
| `WATCHER_WEBHOOK_URL` | One trusted HTTPS endpoint with no URL credentials, query or fragment. Redirects are rejected. |
| `WATCHER_WEBHOOK_KEY` | A dedicated 32-byte random key encoded as 64 hex digits. Keep it separate from portal and Watcher keys. |

Registration alone subscribes nobody. Use a verified destination with channel
`webhook`, instance `default` and the receiver's opaque recipient reference.
A recipient never chooses the endpoint. Treat the endpoint as a trusted service
because even the existence of an appointment is sensitive.

The adapter posts JSON. The version 1 body includes `delivery_id`, `recipient` and
`kind`. A `reconnect_required` event contains only these fields. Other events
include `watch_id` and either `slot_ids` for `slots_found` or `booking_id` for
a booking notice. It excludes patient names, service names, credentials, portal
payloads and booking attempt keys.

On the receiver, verify the `X-Watcher-Timestamp` Unix seconds against a short
clock window. Compute HMAC-SHA256 with the decoded key over the ASCII timestamp,
a dot and the exact request body bytes. Compare `sha256=` plus lowercase hex
to `X-Watcher-Signature` in constant time. Before acting, deduplicate by source
installation and `delivery_id`. Rotate the key and installation namespace after
resetting the database.

Return 2xx only after durable acceptance. Return 429 with Retry-After only when
the event definitely did not enter the receiver's queue. The sender waits at
least one minute before retrying. HTTP 408, 5xx and network failures have
unknown outcomes and are not retried automatically. Other responses reject
the event. The request deadline is ten seconds.
