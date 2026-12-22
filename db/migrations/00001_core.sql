-- +goose Up
CREATE TABLE actors (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    role text NOT NULL CHECK (role IN ('customer','restaurant','rider','admin')),
    UNIQUE (id, role)
);
CREATE TABLE restaurants (
    id uuid PRIMARY KEY,
    role text GENERATED ALWAYS AS ('restaurant'::text) STORED,
    lat double precision NOT NULL CHECK (lat BETWEEN -85.05112878 AND 85.05112878),
    lng double precision NOT NULL CHECK (lng BETWEEN -180 AND 180),
    FOREIGN KEY (id, role) REFERENCES actors(id, role)
);
CREATE TABLE riders (
    id uuid PRIMARY KEY,
    role text GENERATED ALWAYS AS ('rider'::text) STORED,
    capacity integer NOT NULL CHECK (capacity > 0),
    active_order_count integer NOT NULL DEFAULT 0 CHECK (active_order_count >= 0),
    reserved_count integer NOT NULL DEFAULT 0 CHECK (reserved_count >= 0),
    CHECK (active_order_count + reserved_count <= capacity),
    FOREIGN KEY (id, role) REFERENCES actors(id, role)
);
CREATE TABLE orders (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    customer_id uuid NOT NULL,
    customer_role text GENERATED ALWAYS AS ('customer'::text) STORED,
    FOREIGN KEY (customer_id, customer_role) REFERENCES actors(id, role),
    restaurant_id uuid NOT NULL REFERENCES restaurants,
    assigned_rider_id uuid REFERENCES riders,
    total bigint NOT NULL CHECK (total > 0),
    delivery_lat double precision NOT NULL CHECK (delivery_lat BETWEEN -90 AND 90),
    delivery_lng double precision NOT NULL CHECK (delivery_lng BETWEEN -180 AND 180),
    status text NOT NULL DEFAULT 'PLACED' CHECK (status IN ('PLACED','ACCEPTED','READY','PICKED_UP','DELIVERED','CANCELLED')),
    payment_status text NOT NULL DEFAULT 'PENDING' CHECK (payment_status IN ('PENDING','SUCCEEDED')),
    refund_required boolean GENERATED ALWAYS AS (status='CANCELLED' AND payment_status='SUCCEEDED') STORED,
    CHECK (status IN ('PLACED','CANCELLED') OR payment_status='SUCCEEDED'),
    CHECK (status NOT IN ('PICKED_UP','DELIVERED') OR assigned_rider_id IS NOT NULL),
    CHECK (status NOT IN ('PLACED','ACCEPTED') OR assigned_rider_id IS NULL),
    idempotency_key text NOT NULL CHECK (length(trim(idempotency_key)) > 0),
    request_hash bytea NOT NULL,
    creation_response jsonb NOT NULL,
    UNIQUE (customer_id,idempotency_key),
    UNIQUE (id,total),
    created_at timestamptz NOT NULL DEFAULT now(),
    status_changed_at timestamptz NOT NULL DEFAULT now(),
    assigned_at timestamptz
);
CREATE INDEX unassigned_ready ON orders(status_changed_at) WHERE status='READY' AND assigned_rider_id IS NULL;
CREATE INDEX rider_active ON orders(assigned_rider_id) WHERE status IN ('READY','PICKED_UP');
CREATE TABLE webhook_events (
    event_id text PRIMARY KEY,
    order_id uuid NOT NULL UNIQUE,
    amount bigint NOT NULL,
    FOREIGN KEY (order_id,amount) REFERENCES orders(id,total),
    received_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE dispatch_offers (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    order_id uuid NOT NULL REFERENCES orders,
    rider_id uuid NOT NULL REFERENCES riders,
    status text NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING','ACCEPTED','EXPIRED','CANCELLED')),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    expires_at timestamptz NOT NULL DEFAULT clock_timestamp() + interval '30 seconds',
    CHECK (expires_at > created_at)
);
CREATE UNIQUE INDEX one_live_offer ON dispatch_offers(order_id) WHERE status IN ('PENDING','ACCEPTED');
CREATE INDEX rider_pending ON dispatch_offers(rider_id,expires_at) WHERE status='PENDING';
CREATE INDEX due_offers ON dispatch_offers(expires_at) WHERE status='PENDING';
CREATE INDEX offer_history ON dispatch_offers(order_id,rider_id);
CREATE TABLE outbox (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    topic text NOT NULL,
    payload jsonb NOT NULL,
    available_at timestamptz NOT NULL DEFAULT now(),
    published_at timestamptz
);
CREATE INDEX unpublished ON outbox(available_at,id) WHERE published_at IS NULL;

-- +goose Down
DROP TABLE outbox, dispatch_offers, webhook_events, orders, riders, restaurants, actors;
