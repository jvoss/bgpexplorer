# Sending alerts elsewhere

An alert reaches a chat, a paging tool or your own program in three steps:

1. An administrator adds a **destination** under **Alerts**, **Add destination**.
2. **Test** beside it sends a sample. The page says at once whether it arrived.
3. An operator adds a **rule** under **Alerts** and picks the destination under
   **Send to**. Without a rule, nothing is sent.

| Destination | You need | Ends by itself when the problem is over |
| --- | --- | --- |
| [Discord](#discord) | The URL of a webhook | No, it sends a second message |
| [Slack, Mattermost](#slack-and-mattermost) | The URL of a webhook | No, it sends a second message |
| [Microsoft Teams](#microsoft-teams) | The URL of a workflow | No, it sends a second message |
| [PagerDuty](#pagerduty) | An integration key | Yes |
| [Alertmanager](#prometheus-alertmanager) | Its URL | Yes |
| [Alerta](#alerta) | Its URL and an API key | Yes |
| [Your own webhook](#your-own-webhook) | Its URL | Your program decides |
| [Kafka](#kafka) | A setting on the server, and a topic | Your program decides |

## Before you start

- **The server needs `BGPX_SECRET_KEY`.** It encrypts URLs and keys in the
  database. `setup.sh` for Docker Compose makes one.
- **Addresses inside your network are closed** until you list them, so that nobody
  can use the server to reach what is behind it. This matters for Alertmanager,
  Alerta, Mattermost and webhooks of your own:

  ```sh
  BGPX_WEBHOOK_ALLOW=10.20.0.0/24,192.0.2.10/32
  ```

- **Plain `http://` works only for the addresses in that list.** Everything else
  needs `https://` with a certificate that the server trusts.

Where settings go:

| Installed with | Put them into | Then |
| --- | --- | --- |
| Docker Compose | `config/server.env` | `docker compose up -d server` |
| One container | the file for `--env-file` | remove the container and start it again |
| Kubernetes | `settings:` in your values, passwords into the Secret | `helm upgrade` |

If you run several servers, set the same on all of them.

## Discord

1. In Discord, open the settings of the channel, **Integrations**, **Webhooks**, and
   make a new webhook. Copy its URL.
2. Here, choose **Chat, alerting tool or webhook**, then **Discord**, and paste the
   URL.
3. Choose **Test**.

## Slack and Mattermost

1. In Slack, make an app with **Incoming Webhooks** turned on, and add a webhook for
   the channel. In Mattermost, add an incoming webhook under **Integrations**. Copy
   the URL.
2. Here, choose **Chat, alerting tool or webhook**, then **Slack or Mattermost**, and
   paste the URL.
3. Choose **Test**. A Mattermost of your own is often on a private address, see
   [before you start](#before-you-start).

## Microsoft Teams

1. In Teams, open **Workflows** and make one that posts to a channel when a webhook
   request is received. Copy its URL.
2. Here, choose **Chat, alerting tool or webhook**, then **Microsoft Teams**, and paste
   the URL.
3. Choose **Test**. The server learns only that the workflow took the message, so
   look into the channel too.

A chat gets one message for all events that happen together. It names up to 20.

## PagerDuty

1. In PagerDuty, open the service, **Integrations**, and add **Events API v2**. Copy
   the integration key.
2. Here, choose **Chat, alerting tool or webhook**, then **PagerDuty**, and paste the
   key.
3. Choose **Test**. It opens an incident and resolves it right away, so somebody may
   be paged.

Accounts in the EU have another address. The form does not ask for it, but the
[API](API.md) takes it:

```sh
curl -X POST https://bgp.example.net/api/v1/alerts/destinations \
  -H "Authorization: Bearer $BGPX_KEY" -H 'Content-Type: application/json' \
  -d '{"name": "PagerDuty", "kind": "webhook", "format": "pagerduty",
       "url": "https://events.eu.pagerduty.com/v2/enqueue", "token": "INTEGRATION_KEY"}'
```

## Prometheus Alertmanager

1. If it has a private address, add that to `BGPX_WEBHOOK_ALLOW`.
2. Here, choose **Chat, alerting tool or webhook**, then **Prometheus Alertmanager**.
   Enter its address, such as `http://10.20.0.5:9093`. `/api/v2/alerts` is added. The
   token is only for a proxy in front of it that asks for one.
3. Choose **Test**.

Route by these labels: `alertname` (the kind of anomaly, `session` or `route`),
`severity`, `rule`, `service="bgpexplorer"`, and where they apply `router`,
`collector`, `family`, `prefix` and `rd`.

## Alerta

1. In Alerta, make an API key that may write alerts. If Alerta has a private address,
   add that to `BGPX_WEBHOOK_ALLOW`.
2. Here, choose **Chat, alerting tool or webhook**, then **Alerta**. Enter the address
   of its API, such as `https://alerta.example.net/api`, and the key. `/alert` is added.
3. Choose **Test**.

Alerts come with the environment `Production` and the service `bgpexplorer`.

## Your own webhook

Choose **Chat, alerting tool or webhook**, then **Webhook, JSON**, and enter the URL.
After you add it, the page shows a **secret** once. Copy it.

Each request is a `POST` with one or more [events](#what-an-event-holds):

```json
{"events": [{"id": "session-32", "type": "session.down", "…": "…"}]}
```

- Answer with a status from 200 to 299 within ten seconds. Anything else counts as
  not delivered, and the same events come again later. Use `id` to notice repeats.
- The header `X-Bgpx-Signature` proves where a request comes from. It looks like
  `t=1798380199,v1=5f2c…`. The second part is an HMAC-SHA256 with the secret, over
  the time, a dot and the body as it came:

  ```python
  import hashlib, hmac, time

  def genuine(secret: str, header: str, body: bytes) -> bool:
      parts = dict(p.split("=", 1) for p in header.split(","))
      want = hmac.new(secret.encode(), parts["t"].encode() + b"." + body, hashlib.sha256)
      fresh = abs(time.time() - int(parts["t"])) < 300
      return fresh and hmac.compare_digest(want.hexdigest(), parts["v1"])
  ```

## Kafka

The brokers are a setting of the server, and the page only asks for a topic. Until
the setting is there, adding a topic fails with "Kafka needs BGPX_KAFKA_BROKERS to
be set on the server".

1. Make the topic. The server does not make it.

   ```sh
   kafka-topics.sh --bootstrap-server kafka1.example.net:9092 --create --topic bgp-alerts --partitions 3
   ```

2. Set the brokers, and start the server again as [above](#before-you-start):

   ```sh
   BGPX_KAFKA_BROKERS=kafka1.example.net:9093,kafka2.example.net:9093
   BGPX_KAFKA_TLS=true
   BGPX_KAFKA_USERNAME=bgpexplorer
   BGPX_KAFKA_PASSWORD=…
   BGPX_KAFKA_MECHANISM=scram-sha-512
   ```

   Only the first is always needed. `BGPX_KAFKA_TLS` turns on encryption, with a
   certificate that the server trusts. Client certificates are not supported. The
   mechanism is `plain`, `scram-sha-256` or `scram-sha-512`, which is the default when
   there is a username. The password can come from a file:
   `BGPX_KAFKA_PASSWORD_FILE`. The user needs the right to write to the topic.

3. Under **Alerts**, **Add destination**, choose the type **Kafka topic** and enter the
   topic, here `bgp-alerts`.
4. Read along, and choose **Test**:

   ```sh
   kafka-console-consumer.sh --bootstrap-server kafka1.example.net:9092 --topic bgp-alerts
   ```

   If your brokers need TLS or a password, these two tools need them as well, in a
   file for `--command-config` and `--consumer.config`.

5. Add a rule that sends to it.

Each message is one [event](#what-an-event-holds) as JSON. Its key is `about`, so
everything about one route, session or anomaly stays in one partition and in order.
The header `type` holds the type, to filter without reading the message. A message can
come twice after an outage. Use `id` to notice it.

`BGPX_WEBHOOK_ALLOW` does not apply to brokers, because only whoever runs the server
can set them.

## What an event holds

Your own webhook and Kafka get this:

| Field | Meaning |
| --- | --- |
| `id` | The same when an event is sent again |
| `type` | `anomaly.open`, `anomaly.acknowledged`, `anomaly.resolved`, `session.up`, `session.down`, `route.announce`, `route.withdraw`, `route.away` for a router that stays away with routes of the rule, or `test` |
| `time` | When it happened |
| `title` | One sentence for people |
| `rule` | The name of the rule |
| `status` | `firing` until it is `resolved`, or `event` for what has no end, such as a route change |
| `severity` | `info`, `warning` or `critical` |
| `about` | The same for all events about one thing |
| `data` | The whole anomaly, session or route, as the [API](API.md) returns it |

## When nothing arrives

Look at **Alerts**. A rule that cannot deliver says **Failing** under **State**, with
the reason when you point at it. It keeps its place and goes on from there once the
destination answers.

| It says | Do this |
| --- | --- |
| The address is not allowed | Add the address to `BGPX_WEBHOOK_ALLOW`. The same comes for `http://` to an address that is not in that list |
| The webhook answered with status 401, 403 or 404 | The URL or the key is wrong, or was deleted there. Add the destination again |
| The webhook has no valid certificate | The server does not trust the certificate. Use one from a public authority |
| The webhook host name does not resolve | Check the name, and the DNS that the server uses |
| The webhook did not answer in time | A firewall is in the way, or the other side is busy |
| Kafka needs `BGPX_KAFKA_BROKERS` | See [Kafka](#kafka) |
| Cannot decrypt the destination | `BGPX_SECRET_KEY` has changed. Add the destination again |

If **Test** works but no alert comes, no rule matches. Check that the rule is not
paused, what it watches, and its lowest severity. Alerts during
[planned work](MONITORING.md#alerts) wait until it ends.
