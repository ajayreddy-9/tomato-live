"""Exercise the local API with freshly provisioned test identities."""
import hashlib
import hmac
import json
import os
import sys
import time
import uuid
from urllib import request, error


def call(path, data=None, actor=None, expected=200, **headers):
    body = json.dumps(data).encode() if data is not None else None
    if actor:
        headers["Authorization"] = "Bearer " + actor["token"]
    if path == "/payments/webhook":
        stamp = str(int(time.time()))
        sig = hmac.new(os.environ["WEBHOOK_SECRET"].encode(),
                       stamp.encode() + b"." + body, hashlib.sha256)
        headers["X-Signature"] = f"t={stamp},v1={sig.hexdigest()}"
    headers["Content-Type"] = "application/json"
    req = request.Request("http://127.0.0.1:8080/api" + path, body, headers)
    try:
        response = request.urlopen(req, timeout=25)
    except error.HTTPError as exc:
        response = exc
    with response:
        assert response.status == expected, (path, response.status, expected)
        return json.loads(response.read() or b"null")


if "--disabled" in sys.argv:
    call("/eval/actors", {}, expected=404)
    print("Evaluation hook disabled")
    sys.exit()

point = {"lat": 17.42, "lng": 70 + uuid.uuid4().int % 100000 / 10000}
call("/eval/actors", {}, expected=400)
actors = call("/eval/actors", dict(riders=2, restaurants=1, customers=2,
                                    near=point, rider_capacity=2))
assert {k: len(v) for k, v in actors.items()} == dict(riders=2, restaurants=1, customers=2)
rider, other = actors["riders"]
assert rider["capacity"] == 2
customer, stranger = actors["customers"]
shop = actors["restaurants"][0]
location = f"/riders/{rider['id']}/location"
call(location, point, other, 403)
call(location, point, rider, 204)
call(f"/riders/{other['id']}/location", dict(lat=17.425, lng=point["lng"]), other, 204)
drop = dict(lat=17.44, lng=point["lng"])
order = dict(restaurant_id=shop["id"], delivery_address=drop, total=12500)
key = {"Idempotency-Key": str(uuid.uuid4())}
placed = call("/orders", order, customer, 201, **key)
assert placed == call("/orders", order, customer, 201, **key)
path = "/orders/" + placed["id"]
call(path, actor=stranger, expected=404)


def ask(question, actor=customer, expected=200):
    return call("/support/ask", dict(order_id=placed["id"], question=question), actor, expected)


ask("Where is my order?", stranger, 404)
ask("Where is my order?", rider, 403)
call("/support/ask", dict(order_id=str(uuid.uuid4()), question="Where?"), customer, 404)
pending = ask("Why is it late?")
assert pending["order_status"] == "PLACED"
assert pending["delay_reason"] == "PAYMENT_PENDING"
call(path + "/status", dict(status="ACCEPTED"), shop, 409)
event = dict(id=str(uuid.uuid4()), type="payment.succeeded",
             data=dict(order_id=placed["id"], amount=12500))
call("/payments/webhook", event)
call("/payments/webhook", event, expected=409)
for status in ("ACCEPTED", "READY"):
    call(path + "/status", dict(status=status), shop)
assert call(path, actor=customer)["status"] == "READY"
print("Customer checkout through READY passed")


def offers_url(person):
    return f"/riders/{person['id']}/offers"


def wait_offer(person, timeout):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        offers = call(offers_url(person), actor=person)["offers"]
        for offer in offers:
            if offer["order_id"] == placed["id"]:
                return offers_url(person) + "/" + offer["offer_id"] + "/accept"
        time.sleep(0.25)
    raise AssertionError("Timed out waiting for dispatch")


call(offers_url(rider), actor=other, expected=403)
accept = wait_offer(rider, 8)
if "--expiry" in sys.argv:
    start = time.monotonic()
    next_accept = wait_offer(other, 38)
    print("Redispatched after %.2f seconds" % (time.monotonic() - start))
    call(accept, {}, rider, 409)
    rider, accept = other, next_accept
track = path + "/track"
call(track, expected=401)
call(track, actor=stranger, expected=404)
call(track, actor=rider, expected=403)


def connect():
    req = request.Request("http://127.0.0.1:8080/api" + track,
                          headers={"Authorization": "Bearer " + customer["token"]})
    stream = request.urlopen(req, timeout=5)
    assert stream.headers.get_content_type() == "text/event-stream"
    return stream


def snapshot(stream, status):
    for line in stream:
        if line.startswith(b"data: "):
            data = json.loads(line[6:])
            assert data["status"] == status, data
            return data
    raise AssertionError("Stream closed early")


stream = connect()
assert snapshot(stream, "READY")["eta_seconds"] is None
assigned = call(accept, {}, rider)
assert snapshot(stream, "READY")["eta_seconds"] > 0
assert assigned["assigned_rider_id"] == rider["id"]
call(accept, {}, rider, 409)
call(path + "/status", dict(status="PICKED_UP"), rider)
picked = snapshot(stream, "PICKED_UP")
move = dict(lat=17.435, lng=point["lng"])
call(f"/riders/{rider['id']}/location", move, rider, 204)
moving = snapshot(stream, "PICKED_UP")
assert moving["rider_lat"] == move["lat"]
assert 0 < moving["eta_seconds"] < picked["eta_seconds"]
answer = ask("Where is my order?")
assert answer["order_status"] == "PICKED_UP"
assert answer["grounded_facts"]["eta_seconds"] == moving["eta_seconds"]
assert answer["grounded_facts"]["rider_lat"] == moving["rider_lat"]
stream.close()
with connect() as resumed:
    assert snapshot(resumed, "PICKED_UP") == moving
    call(path + "/status", dict(status="DELIVERED"), rider)
    final = snapshot(resumed, "DELIVERED")
    assert final["eta_seconds"] == 0 and final["rider_lat"] is None
    assert not resumed.read().strip()
print("Tracking, ETA, authorization and reconnect passed")
assert call(path, actor=customer)["status"] == "DELIVERED"
done = ask("Where is my order?")
assert done["order_status"] == "DELIVERED"
assert done["grounded_facts"]["eta_seconds"] == 0
print("Dispatch, delivery and grounded support passed")
