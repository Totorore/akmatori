# Webhook channel

The **Webhook** connector posts Akmatori's outbound messages as signed JSON to an HTTP endpoint you
run. It is the generic channel for everything that is not a chat product: automation platforms
(n8n, Node-RED, Zapier-style relays), notification services, ticketing bridges, and agent control
planes that should pick up an incident when Akmatori has finished or needs a decision.

Like Telegram, Discord and Zulip it is outbound only. Everything that can target a channel can
target a webhook channel: alert sources (results of investigations), cron jobs (their reports) and
the workspace default channel.

## Setup

1. **Connectors → Add → Webhook.** Credentials:
   - `url` (required): absolute `http://` or `https://` URL that receives the POSTs.
   - `secret` (optional): shared secret. Each body is signed with HMAC-SHA256 and the hex digest
     is sent as `X-Akmatori-Signature: sha256=<hex>`.
   - `auth_token` (optional): sent as `Authorization: Bearer <token>`.
2. **Channels → New channel.** The channel ID (`external_id`) is a free-form target string that is
   passed through in every payload, for example a room, a thread id or a queue name, so one endpoint
   can serve several channels. Tick `is_default_post` to make it the default destination.
3. **Test** on the connector sends an `event: "test"` payload and reports the host that answered.

With the API: `POST /api/integrations {"provider":"webhook","name":"Relay","credentials":{"url":"https://relay.example/akmatori","secret":"..."}}`
then `POST /api/channels {"integration_uuid":"...","external_id":"ops","display_name":"Ops","can_post":true,"is_default_post":true}`.

## Requests

One `POST` per message, reply, update or test. Headers:

| Header | Value |
|---|---|
| `Content-Type` | `application/json` |
| `X-Akmatori-Event` | `message`, `reply`, `update` or `test` |
| `X-Akmatori-Delivery` | unique id of this delivery (use it to deduplicate retries) |
| `X-Akmatori-Signature` | `sha256=<hex HMAC-SHA256 of the raw body>` when a secret is set |
| `Authorization` | `Bearer <auth_token>` when set |
| `User-Agent` | `Akmatori-Webhook/1` |

Body:

```json
{
  "version": 1,
  "event": "message",
  "delivery_id": "6f1c…",
  "sent_at": "2026-12-15T09:12:03Z",
  "channel": {"uuid": "…", "external_id": "ops", "display_name": "Ops"},
  "message": {
    "id": "3a9e…",
    "parent_id": "",
    "text": "**Disk full on web-1** …",
    "format": "markdown"
  }
}
```

- `message.text` is provider-neutral GitHub-flavored Markdown, the same text the chat providers
  render. It is not truncated.
- `event: "reply"` carries the parent's id in `message.parent_id`; `event: "update"` carries the id
  of the message whose text changed in `message.id`.
- `event: "test"` has no `message` and `channel.external_id` is `"test"`.

## Responses

Answer with any 2xx status. A JSON body `{"message_id": "<your id>"}` on a `message` or `reply`
makes Akmatori use that id in later `reply` and `update` events, so you can map them to your own
objects. Without it Akmatori's generated id is used.

A `429` with `Retry-After` (seconds, at most 30) is retried once. Any other non-2xx status fails
the post and is logged with the first 200 characters of the response body. The request times out
after 20 seconds and follows the Slack proxy toggle in **Settings → Proxy** like the other
messaging providers.

## Verifying the signature

```python
import hmac, hashlib
expected = "sha256=" + hmac.new(secret.encode(), raw_body, hashlib.sha256).hexdigest()
ok = hmac.compare_digest(expected, request.headers["X-Akmatori-Signature"])
```

Reject requests whose signature does not match or whose `X-Akmatori-Delivery` you have already
seen.
