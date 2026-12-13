# Recorded notification deliveries

Mount `notifications.Wrap` **inside** the loopback viewer gate. Only an
authenticated operator of the entire private snapshot should see this
endpoint. It is not a per-tenant or live notification service.

`GET /api/notifications/deliveries` (also under `/api/v1`) returns
`snapshot: true`, `items` in descending delivery ID order, and overall
`counts` for all four states, including zeros. `X-Noust-Notification-Source:
snapshot` labels the source. The counts are independent of filters and
page size.

- `limit`: 1–500, default 100. Invalid limits return 422.
- `state`: exactly `retrying`, `held`, `sent` or `failed`.
- `channel`: exact instance name, not a recipient address. Accepts the
  configuration grammar `^[a-z][a-z0-9_-]{0,31}$`, narrower than Python's
  unrestricted listing filter. Matching can reveal the presence of a
  known name. It does not grant access to the named channel.
- Filters apply before the limit. The last value for each parameter wins.
  Malformed queries and invalid state or channel names return 400.
  Missing, unreadable or invalid history returns 503, not empty success.

Each item contains its numeric row ID, state, attempts, creation and
update timestamps (epoch seconds), optional recorded next-attempt time
and hold reason (`quiet`, `flood`, `summary` or null). The timestamp is
what the snapshot recorded; nothing will be scheduled. `can_retry` is
always false. There is no send, sweep, retry or channel configuration.

This is deliberately a **smaller** response than Python's
`DeliveryModel`. Channel names are never returned. Notification IDs,
event labels, channel type, subject, raw errors and payloads are not
selected. The bundled settings UI may expect fields and actions that
are unavailable here.

References: `src/noust/core/notification_ledger.py`,
`src/noust/web/api/notifications.py` and
`src/noust/validators/object_names.py`. Run
`go test -race ./internal/state ./internal/notifications` against
synthetic fixtures only. The HTTP checks exercise the real gate in
process without listening on any port.
