CREATE TABLE sales (
  id text PRIMARY KEY,
  name text NOT NULL,
  total_units int NOT NULL CHECK (total_units > 0),
  price_cents int NOT NULL CHECK (price_cents > 0),
  currency text NOT NULL DEFAULT 'INR',
  strategy text NOT NULL CHECK (strategy IN ('naive','single_row','unit_rows')),
  per_user_limit int NOT NULL DEFAULT 1,
  starts_at timestamptz NOT NULL,
  reservation_ttl interval NOT NULL DEFAULT '120 seconds',
  payment_window interval NOT NULL DEFAULT '60 seconds',   -- extra time after reserved_until while a payment is pending
  final_sold_out boolean NOT NULL DEFAULT false
);

CREATE TABLE stock (            -- used by naive and single_row only
  sale_id text PRIMARY KEY REFERENCES sales,
  remaining int NOT NULL
);

CREATE TABLE units (
  sale_id text NOT NULL REFERENCES sales,
  id int NOT NULL,                                   -- 1..total_units
  status text NOT NULL CHECK (status IN ('available','reserved','sold')),
  order_id uuid NULL,
  PRIMARY KEY (sale_id, id)
);
CREATE INDEX units_available ON units (sale_id, id) WHERE status = 'available';

CREATE TABLE orders (
  id uuid PRIMARY KEY,                               -- UUIDv7
  sale_id text NOT NULL REFERENCES sales,
  user_id text NOT NULL,
  unit_id int NULL,
  status text NOT NULL CHECK (status IN ('reserved','payment_pending','paid','payment_failed','expired','cancelled','refund_pending','refunded')),
  amount_cents int NOT NULL,
  reserved_until timestamptz NOT NULL,
  payment_deadline timestamptz NULL,                 -- set when checkout starts: reserved_until + payment_window
  payment_unresolved boolean NOT NULL DEFAULT false, -- released while the provider was unreachable
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX orders_one_live_per_user ON orders (sale_id, user_id)
  WHERE status IN ('reserved','payment_pending','paid');      -- enforces per_user_limit = 1
CREATE INDEX orders_reserved_expiry ON orders (reserved_until) WHERE status = 'reserved';
CREATE INDEX orders_pending ON orders (payment_deadline) WHERE status = 'payment_pending';

CREATE TABLE payments (
  order_id uuid PRIMARY KEY REFERENCES orders,
  provider_key text NOT NULL UNIQUE,                 -- 'pay-' || order_id  (deterministic)
  intent_id text NULL UNIQUE,                        -- known once payfake answers
  status text NOT NULL CHECK (status IN ('creating','processing','succeeded','failed','canceled','unknown')),
  last_event_seq int NOT NULL DEFAULT 0,             -- highest provider event sequence applied
  created_at timestamptz NOT NULL DEFAULT now(),
  next_check_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE refunds (
  order_id uuid PRIMARY KEY REFERENCES orders,
  provider_key text NOT NULL UNIQUE,                 -- 'refund-' || order_id
  status text NOT NULL CHECK (status IN ('requested','succeeded','failed')),
  created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE webhook_events (
  provider_event_id text PRIMARY KEY,                -- dedupe
  intent_id text NOT NULL, seq int NOT NULL, type text NOT NULL,
  received_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE idempotency_keys (
  user_id text NOT NULL, key text NOT NULL,
  endpoint text NOT NULL, request_hash bytea NOT NULL,
  response_status int NOT NULL, response_body jsonb NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (user_id, key)
);

CREATE TABLE outbox (
  id bigserial PRIMARY KEY,
  event_id uuid NOT NULL UNIQUE,                     -- consumers dedupe on this
  topic text NOT NULL CHECK (topic IN ('order.paid','refund.requested')),
  payload jsonb NOT NULL,
  attempts int NOT NULL DEFAULT 0,
  next_attempt_at timestamptz NOT NULL DEFAULT now(),
  processed_at timestamptz NULL
);
CREATE INDEX outbox_pending ON outbox (next_attempt_at) WHERE processed_at IS NULL;
