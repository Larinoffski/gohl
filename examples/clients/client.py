# Sends one usage event to metering. Standard library only.
# Usage: METERING_URL=http://host:8080 METERING_TOKEN=... python client.py TENANT METER QUANTITY
import json, os, random, sys, time, urllib.error, urllib.request, uuid
from datetime import datetime, timezone

URL, TOKEN = os.environ["METERING_URL"], os.environ["METERING_TOKEN"]
ATTEMPTS, TIMEOUT = 5, 3  # at most 5 tries, 3 s each

def new_event(tenant, meter, quantity):
    # Call this when the business event happens, not when the send is retried.
    return {"event_id": str(uuid.uuid4()), "tenant_id": tenant, "meter": meter, "quantity": quantity,
            "occurred_at": datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")}

def backoff(attempt):  # exponential, with jitter, when the server gave no Retry-After
    return min(30, 2 ** attempt) * random.uniform(0.5, 1)

def send(event):
    body = json.dumps({"events": [event]}).encode()  # the same body, the same event_id, on every try
    headers = {"Authorization": "Bearer " + TOKEN, "Content-Type": "application/json"}
    for attempt in range(1, ATTEMPTS + 1):
        try:
            req = urllib.request.Request(URL + "/v1/events", body, headers)
            with urllib.request.urlopen(req, timeout=TIMEOUT) as resp:
                return json.load(resp)
        except urllib.error.HTTPError as e:
            if e.code < 500 or attempt == ATTEMPTS:
                raise  # 4xx is not retried
            retry_after = e.headers.get("Retry-After")
            delay = max(1, min(int(retry_after), 30)) if retry_after else backoff(attempt)
        except (urllib.error.URLError, TimeoutError):
            if attempt == ATTEMPTS:
                raise
            delay = backoff(attempt)
        time.sleep(delay)

if __name__ == "__main__":
    tenant, meter, quantity = sys.argv[1], sys.argv[2], int(sys.argv[3])
    print(send(new_event(tenant, meter, quantity)))
