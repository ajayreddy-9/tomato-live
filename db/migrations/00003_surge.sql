-- +goose Up
CREATE INDEX ready_restaurant_demand ON orders(restaurant_id)
WHERE status='READY' AND assigned_rider_id IS NULL;
-- +goose Down
DROP INDEX ready_restaurant_demand;
