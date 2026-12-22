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

point = {"lat": 17.42, "lng": 78.45}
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
order = dict(restaurant_id=shop["id"], delivery_address=point, total=12500)
key = {"Idempotency-Key": str(uuid.uuid4())}
placed = call("/orders", order, customer, 201, **key)
assert placed == call("/orders", order, customer, 201, **key)
path = "/orders/" + placed["id"]
call(path, actor=stranger, expected=404)
call(path + "/status", dict(status="ACCEPTED"), shop, 409)
event = dict(id=str(uuid.uuid4()), type="payment.succeeded",
             data=dict(order_id=placed["id"], amount=12500))
for _ in range(2):
    call("/payments/webhook", event)
for status in ("ACCEPTED", "READY"):
    call(path + "/status", dict(status=status), shop)
assert call(path, actor=customer)["status"] == "READY"
print("Customer checkout through READY passed")
