-- +goose Up
CREATE INDEX dispatch_attempt_history ON outbox ((payload->>'order_id'),published_at)
WHERE topic='dispatch:attempt';
-- +goose Down
DROP INDEX dispatch_attempt_history;
