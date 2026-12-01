# Example clients

Three minimal clients for `POST /v1/events`, one per language, standard library only (no SDK): [client.rb](client.rb) (Ruby), [client.php](client.php) (PHP), [client.py](client.py) (Python). Copy the one you need into your application's background job (Sidekiq, Laravel queue, a Celery task).

Each one:

- reads the base URL and the application token from `METERING_URL` and `METERING_TOKEN`;
- creates the event, with its `event_id` (UUID v4) and `occurred_at`, at the moment of the business event, in `new_event`, and sends the same body on every try, so a retry is deduplicated by `(tenant_id, event_id)`;
- uses a 3-second timeout and at most 5 attempts;
- retries on every `5xx` (`503` included) and on timeouts or connection errors, with the same body; a `4xx` (`400`, `401`, `413`, `415`) is an error, never retried;
- waits `Retry-After` seconds when the server sends it (clamped to 1 to 30), otherwise an exponential backoff with jitter: `min(30, 2^attempt)` seconds times a random 0.5 to 1.

Usage, with the stack of the repository root running (`make up`, then `METERING_TOKEN` is the first token of `envs/mock.env`):

```sh
METERING_URL=http://127.0.0.1:3200 METERING_TOKEN=<token> python client.py acme search_request 1
METERING_URL=http://127.0.0.1:3200 METERING_TOKEN=<token> ruby client.rb acme search_request 1
METERING_URL=http://127.0.0.1:3200 METERING_TOKEN=<token> php client.php acme search_request 1
```

A successful run prints the answer, `{"accepted":1}`. Tested by `make e2e` in the official `ruby`, `php` and `python` images (pinned in `scripts/e2e.sh`). The contract, including the retry rules, is [api/openapi.yaml](../../api/openapi.yaml).
