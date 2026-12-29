-- The provider's own ledger. The shop can only reach it through the API.
CREATE TABLE intents (
  id text PRIMARY KEY,
  idempotency_key text NOT NULL UNIQUE,
  order_id text NOT NULL,
  amount int NOT NULL CHECK (amount > 0),
  currency text NOT NULL,
  status text NOT NULL CHECK (status IN ('processing','succeeded','failed','canceled')),
  event_seq int NOT NULL DEFAULT 0,             -- grows by one with every event about this intent
  finalize_at timestamptz NOT NULL,             -- when a processing intent gets its result
  answer_lost boolean NOT NULL DEFAULT false,   -- the create worked, but the answer was dropped on purpose
  created_at timestamptz NOT NULL DEFAULT now(),
  finalized_at timestamptz NULL
);
CREATE INDEX intents_order ON intents (order_id);
CREATE INDEX intents_processing ON intents (finalize_at) WHERE status = 'processing';

CREATE TABLE refunds (
  id text PRIMARY KEY,
  idempotency_key text NOT NULL UNIQUE,
  intent_id text NOT NULL REFERENCES intents,
  amount int NOT NULL CHECK (amount > 0),
  status text NOT NULL CHECK (status IN ('processing','succeeded')),
  finalize_at timestamptz NOT NULL,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX refunds_intent ON refunds (intent_id);
CREATE INDEX refunds_processing ON refunds (finalize_at) WHERE status = 'processing';

-- One row per delivery. event_id is not unique, because a duplicated event is delivered twice.
CREATE TABLE pending_webhooks (
  id bigserial PRIMARY KEY,
  event_id uuid NOT NULL,
  order_id text NOT NULL,
  body bytea NOT NULL,                          -- kept byte for byte, because it gets signed
  deliver_at timestamptz NOT NULL,
  attempts int NOT NULL DEFAULT 0,
  dropped boolean NOT NULL DEFAULT false,       -- lost on purpose, and never delivered
  delivered_at timestamptz NULL
);
CREATE INDEX webhooks_due ON pending_webhooks (deliver_at) WHERE delivered_at IS NULL AND NOT dropped;

-- What the fake mail service received.
CREATE TABLE messages (
  event_id uuid PRIMARY KEY,
  order_id text NOT NULL,
  kind text NOT NULL,
  deliveries int NOT NULL DEFAULT 1,            -- more than one means that duplicates were absorbed
  received_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX messages_order ON messages (order_id);
