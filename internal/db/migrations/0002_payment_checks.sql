-- The reconciler looks for payments and refunds that have waited too long for news.
CREATE INDEX payments_due ON payments (next_check_at) WHERE status IN ('creating','processing','unknown');
ALTER TABLE refunds ADD COLUMN next_check_at timestamptz NOT NULL DEFAULT now() + interval '5 seconds';
CREATE INDEX refunds_due ON refunds (next_check_at) WHERE status = 'requested';
