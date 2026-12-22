# hc-webhook-plugin

Official Apito plugin. Sends a project's engine events to your own URLs, each request signed with
the endpoint's secret.

## Install

```
apito plugin add hc-webhook-plugin
```

Activate it on a project, then open **Settings → Event webhooks** to add endpoints.

## Endpoints

Each endpoint has a URL (https), the events it takes (types or families such as `invoice.*`;
empty for every event), an on/off switch and a signing secret. The secret is shown once when the
endpoint is added or rotated. **Send test event** posts a `test.ping` and shows the answer.

Endpoints are stored in `webhooks.db` (SQLite) in the plugin's data folder (`APITO_PLUGIN_DATA_DIR`,
set by the engine), so engine backups cover them. An `endpoints.json` left by an earlier build is
imported once and renamed to `endpoints.json.imported`. Only signed-in console users of the project can change them; API keys and app
users cannot.

## What a receiver gets

`POST` with the event as JSON:

```json
{"id":"01J…","type":"invoice.paid","version":1,"occurred_at":"2026-12-22T10:00:00Z",
 "project_id":"…","tenant_id":"…","idempotency_key":"invoice.paid:…","data":{"amount":1999,"currency":"BDT"}}
```

Headers:

| Header | Value |
|--------|-------|
| `X-Apito-Signature` | `sha256=` + hex HMAC-SHA256 of the raw body with the endpoint secret |
| `X-Apito-Event-Id` | Event id; use it to skip an event you already handled |
| `X-Apito-Event-Type` | Event type |
| `X-Apito-Delivery-Attempt` | 1 for the first try |

Verify in Node:

```js
const expected = "sha256=" + crypto.createHmac("sha256", secret).update(rawBody).digest("hex");
const ok = crypto.timingSafeEqual(Buffer.from(expected), Buffer.from(req.headers["x-apito-signature"]));
```

Answer 2xx within 10 seconds. Anything else (or a redirect) is retried by the engine after 1m, 5m,
30m, 2h and 6h; endpoints that already accepted the event are not called again. After the last try
the event is listed under Failed deliveries on the plugin's Events tab, where it can be retried.

## Env vars

| Key | Purpose |
|-----|---------|
| `WEBHOOK_ALLOW_HTTP` | `true` allows `http://` URLs (local testing only) |
| `WEBHOOK_ALLOW_PRIVATE` | `true` allows private, loopback and link-local addresses (local testing only) |

## Build

```
make build            # Go binary
cd ui && npm ci && npm run build   # ui.js (settings page)
```

License: Apache-2.0.
