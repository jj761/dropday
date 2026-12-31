# API

Every answer is JSON. Errors look like `{"error": "code"}`, sometimes with more fields.

Buyers send `Authorization: Bearer <token>`. Requests that change something also need an `Idempotency-Key` with 1 to 64 letters, digits, `-` or `_`; cancelling does not, because cancelling twice is harmless. A repeat with the same key gets the stored answer and the header `Idempotent-Replayed: true`. The same key for a different request is refused with `422 idempotency_key_reused`.

## For buyers (port 8080)

### `POST /auth/dev-login`
Gives out a token for a user name. For local use only: there is no password.

### `GET /sales/{sale}`
`status` is `upcoming`, `live` or `sold_out`. `available_hint` is a rough count, or `null` if unknown.

### `POST /sales/{sale}/reserve`

| Status | Body | Meaning |
|---|---|---|
| 201 | `order_id`, `unit_id`, `reserved_until`, `status` | You have a unit until that time. |
| 200 | the same, and `already_have: true` | You already had one. |
| 409 | `unavailable`, `final: false`, `retry_after_ms` | Nothing is free right now, but units may come back. |
| 409 | `sold_out`, `final: true` | Everything is sold for good. |
| 425 | `too_early`, `retry_after_ms` | The sale is not open yet. |
| 503 | `busy`, `retry_after_ms` | Send the same request with the same key again. |

### `GET /orders/{id}`
The order with its `status`, `unit_id`, `reserved_until`, `payment_deadline` and `amount_cents`.

### `POST /orders/{id}/checkout`

| Status | Meaning |
|---|---|
| 202 `payment_pending` | The payment has started. Watch the order for the result. |
| 200 | An earlier checkout already got this far; `status` says how far. |
| 410 `expired` | The hold ran out. |
| 409 `invalid_state` | The order has ended in another way. |

### `DELETE /orders/{id}`
Gives a reserved unit back. `409 invalid_state` once checkout has started.

### `POST /webhooks/payments`
For the payment provider. The header `Payfake-Signature` signs the body and the time. Anything but `200` makes the provider try again later.

## For operators (port 8405, bearer token `DD_ADMIN_TOKEN`)

| Request | Purpose |
|---|---|
| `POST /admin/sales` | Create a sale: `id`, `name`, `total_units`, `price_cents`, `strategy`, `starts_at` or `starts_in_seconds`, `reservation_ttl_seconds`, `payment_window_seconds`. |
| `DELETE /admin/sales/{id}` | Remove a sale with everything that belongs to it. Only with `DD_ALLOW_RESET=1`. |
| `GET /admin/stats` | Orders and units by status, for each sale. |
| `GET /admin/backlog` | How many orders, payments and messages are not finished. |

## Dashboard (port 8099)

`GET /` is the page and `GET /stream` its live data as Server-Sent Events. `POST /crowd` and `POST /events` receive the numbers of the simulator and the events of an experiment; both are only for show.
