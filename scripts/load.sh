#!/bin/sh
# Only the temporary project created by this run is removed.
set -eu
# Idle sleep can desynchronize the host signer and the Docker VM.
if [ "$(uname -s)" = Darwin ] && command -v caffeinate >/dev/null 2>&1; then
  caffeinate -i -w "$$" &
fi
export JWT_SECRET=$(openssl rand -hex 32)
export WEBHOOK_SECRET=$(openssl rand -hex 32)
project="tomato-load-$(openssl rand -hex 6)"
compose() {
  if command -v docker-compose >/dev/null 2>&1; then
    docker-compose -p "$project" -f deployments/load.yml "$@"
  else
    docker compose -p "$project" -f deployments/load.yml "$@"
  fi
}
trap 'compose down >/dev/null 2>&1' EXIT
compose up -d --wait
base="http://$(compose port api 8080)"
curl -fsS --retry 6 --retry-connrefused "$base/readyz"
echo
# Verify the signing clocks before creating any orders.
api_time=$(compose exec -T api date +%s)
skew=$(( $(date +%s) - api_time ))
if [ "$skew" -gt 300 ] || [ "$skew" -lt -300 ]; then
  echo "Host and API clocks differ by ${skew}s. Sync the Docker VM clock before testing." >&2
  exit 1
fi
compose exec -T postgres psql -U tomato -v ON_ERROR_STOP=1 <<'SQL'
CREATE TABLE slot_log (active int, reserved int, capacity int);
CREATE FUNCTION log_slots() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO slot_log VALUES(NEW.active_order_count,NEW.reserved_count,NEW.capacity);
 RETURN NEW;
END $$;
CREATE TRIGGER audit_slots AFTER UPDATE ON riders FOR EACH ROW EXECUTE FUNCTION log_slots();
SQL
result=0
go run ./scripts/simulate.go -base "$base" "$@" || result=$?
compose exec -T postgres psql -U tomato -v ON_ERROR_STOP=1 <<'SQL'
WITH latencies AS (
 SELECT o.id,1000*extract(epoch FROM min(f.created_at)-min(b.available_at)) AS ms
 FROM orders o JOIN dispatch_offers f ON f.order_id=o.id
 JOIN outbox b ON b.payload->>'order_id'=o.id::text AND b.topic='dispatch:attempt'
 GROUP BY o.id
)
SELECT count(*) AS offered,round(percentile_disc(0.50) WITHIN GROUP (ORDER BY ms),1) AS p50_ms,
 round(percentile_disc(0.95) WITHIN GROUP (ORDER BY ms),1) AS p95_ms,round(max(ms),1) AS max_ms FROM latencies;
SELECT max(active+reserved) AS peak_slots,count(*) AS recorded_updates FROM slot_log;
SELECT status,count(*) FROM dispatch_offers GROUP BY status;
DO $$
BEGIN
 IF EXISTS(SELECT FROM slot_log WHERE active+reserved>capacity OR active<0 OR reserved<0)
 OR EXISTS(SELECT FROM riders WHERE active_order_count<>0 OR reserved_count<>0)
 OR EXISTS(SELECT FROM dispatch_offers WHERE status='PENDING')
 OR EXISTS(SELECT FROM orders o WHERE o.status<>'DELIVERED' OR
 (SELECT count(*) FROM dispatch_offers f WHERE f.order_id=o.id AND f.status='ACCEPTED')<>1
 OR NOT EXISTS(SELECT FROM dispatch_offers f WHERE f.order_id=o.id AND f.status='ACCEPTED' AND f.rider_id=o.assigned_rider_id))
 THEN RAISE EXCEPTION 'Assignment or capacity audit failed'; END IF;
END $$;
SQL
exit "$result"
