# cpa-guard

`cpa-guard` is a small HTTP retry proxy for a CPA/OpenAI-compatible gateway. It is designed to run beside CLIProxyAPI without changing the gateway's configuration.

```text
Ingress → cpa-guard:8217 → CLIProxyAPI:8317 → OpenAI
```

Sign in at `/guard/` with the configured Mask administrator password, even when masking is disabled. The dashboard lists total duration, upstream duration and response header wait in seconds. Open a request to see each attempt, the timeline, transfer outcome and upstream usage links. The login form replaces HTTP Basic authentication. Sessions expire after 12 hours. Masked originals stay hidden until an authenticated administrator clicks the eye button. [Request journal and timing](docs/masking.md#查看-guard-请求记录)

The version next to **Guard** identifies the process serving the dashboard. Run `cpa-guard --version` to check a binary without loading its configuration. Release builds use the published tag. Local builds fall back to Go build metadata or `dev`. A `+dirty` suffix indicates local changes at build time.

Under [Key 管理](docs/masking.md#key-状态与限速), select **添加 Key** to configure an existing API key before its first request. Enter the full key over HTTPS and optionally set a name, status, credit plan, RPM and concurrency limits. Guard saves the policy locally. CPA still manages credentials and authentication.

Clients can query `GET /v1/models` even when all concurrency slots for their key are in use. Model discovery uses no per-key concurrency slot. RPM, access rules, credit limits and the server-wide `max_inflight` limit still apply.

Open **额度规则** to save weekly and monthly Credit limits with model multipliers. Assign one rule to multiple keys to share the settings. Each key has its own usage and top-ups. The default rates are 1 Credit per Luna token, 20 per Sol token and 80 per Astra token. Other models cost 1 unless overridden. Enter a limit such as `160M` to preview how many tokens it buys for each model. The dashboard displays 160,000,000 Luna tokens, 8,000,000 Sol tokens and 2,000,000 Astra tokens for this example.

Credit limits, top-ups, rates and counters use signed 64-bit integers. Amounts accept shortcuts such as `500K`, `1.5M` and `1B`. The dashboard groups counts with commas. The administration API returns Credit values above 9,007,199,254,740,991 as decimal strings to preserve all digits in JavaScript.

Both enabled limits apply to each request. Zero disables the corresponding limit. The weekly window starts at the first admitted model request and repeats every 168 hours. The monthly window resets at midnight on the chosen day (1–31, default 1), using the last day of shorter months. Top-ups expire at the end of the selected window. Dashboard times and monthly resets use `[guard] timezone` (default `Asia/Shanghai`). Logs use UTC.

Exhausting either limit blocks new requests and WebSocket turns. A local quota `429` includes `error.reset_at` and `error.retry_after`. HTTP also sets `Retry-After`. If both limits are exhausted, the later reset determines the earliest retry. In-flight requests can finish and exceed the allowance. Responses without usable upstream counts incur no deduction. Back up `state/keys.toml` and `state/keys.toml.usage.sqlite` together. [Counting rules and recovery](docs/masking.md#credit-额度)

**编辑** changes a key's policy. **删除** removes its Guard policy and usage while retaining the request history. The upstream credential stays valid. Its next request uses the default rules and puts it back on the list.

Select **锁定（429）** when adding or editing a key to reject all new proxy requests for that key locally. The lock survives restarts. New WebSocket handshakes receive HTTP `429` and new messages on existing connections receive an error event with status `429`. Select **启用** to resume access with the existing RPM and concurrency limits. **禁用（403）** retains the previous disabled behavior.

Starting with v0.2.1, optional text masking runs inside cpa-guard on the same port 8217. The guard masks each request before retrying and restores placeholders in JSON and SSE responses. It preserves the original CPA credential, model ACL and retry-key policy. Starting with v0.2.3, masking requires `MASK_ENABLED=true` and reads `mask.json` from the working directory; use `MASK_CONFIG_FILE` only to override its path. Existing v0.2.2 masking users must add this switch when upgrading. The rules, model inference, cache/scheduler and restoration code reuse pinned Magpie sources, verified against independent reference outputs. No server-side CPA key or client allow list is needed. The standard guard binary includes the masking engine, while optional offline model weights remain a separate download. [Mask configuration](docs/masking.md)

[Codex session recording](docs/sessions.md) is an opt-in server-side feature. For selected keys it archives Codex inputs before masking and final JSON or SSE outputs after restoration. The authenticated Sessions view offers a full audit export and a separate per-request Codex rollout download. It shows the destination folder and the exact `codex resume` command. The restore path is tested with Codex CLI 0.179.0 using `make test-codex-resume`. It requires no Codex client installation or changes. Set `enabled = true` and `allow_keys` in `[sessions]`. Guard generates the archive key on first use. Back up `state/sessions.key` separately from the recordings.

For scheduled backups, set `sync_token` in `[sessions]` to enable the [read-only session API](docs/session-sync.md). Poll `GET /guard/api/v1/sessions` with a cursor and download only newly recorded requests. The token grants access to unmasked content in all recorded sessions. Use HTTPS and keep downloaded files private.

The proxy buffers each request body once, then can replay it on another attempt. It retries only when no upstream response has been sent to the client. By default the retryable statuses are `502`, `503`, and `504`; connection failures and response-header timeouts are also retryable. Once a successful streaming response starts, it is passed through and is never replayed.

WebSocket connections are supported by default, including Codex's `GET /v1/responses` transport. A connection stays open across multiple `response.create` messages and server events. Model access rules inspect each message's `model`. Masking follows the original key's configuration and restores streamed response placeholders, including placeholders split across events. Handshake failures use the existing retry policy. After `101 Switching Protocols`, the connection is never retried or replayed, and the retry time budget no longer limits its lifetime. The dashboard shows one row per connection, with separate handshake and connection durations and the latest recognized turn event. Connection time includes idle time between turns. Per-turn session archives currently cover HTTP JSON and SSE requests.

`MAX_ATTEMPTS` is the total number of attempts, including the first one. It is intentionally capped at 500. Retries use exponential backoff with jitter and honor a bounded `Retry-After`. `MAX_ELAPSED_MS` is a second safety budget; a client-side timeout or cancellation still wins and cannot be overridden by this proxy.

Operational logs include the request path without its query string. They exclude request and response bodies and authorization headers. Session archives are stored separately. Metrics are disabled by default because `/metrics` would otherwise be reachable through a broad ingress path; enable them only behind an internal-only route.

## Unified configuration

Starting with v0.3.0, place `config.toml` in the working directory to configure proxy settings, retries, model ACL and masking together. The installer uses `/home/cliproxy/cpa-guard/config.toml`. Copy [config.example.toml](config.example.toml) for a new installation; existing deployments can keep their legacy configuration until migration. A present TOML file is authoritative, while an absent default retains the existing environment/ACL/JSON behavior. `CONFIG_FILE` overrides the path.

`[mask] allow_keys = ["key-a"]` applies masking only to selected original CPA keys; other keys retain ordinary proxy behavior. The sample starts with masking disabled and an empty key list. [Unified configuration and migration](docs/configuration.md)

## Legacy configuration

Copy `.env.example` to the service's `.env` and adjust the retry budget to the caller's deadline. The important defaults for a local deployment are:

| Variable | Default | Meaning |
| --- | ---: | --- |
| `APP_PORT` | `8217` | Listening port when `LISTEN_ADDR` is unset |
| `GUARD_TIMEZONE` | `Asia/Shanghai` | IANA time zone for dashboard timestamps and monthly token resets |
| `UPSTREAM_URL` | `http://127.0.0.1:8317` | Existing CPA endpoint |
| `MASK_ENABLED` | `false` | Enable masking explicitly; when false or unset, mask files and seeds are ignored |
| `MASK_CONFIG_FILE` | `mask.json` | Configuration in the working directory; required when masking is enabled |
| `PAGOR_MASK_SEED` | unset | Stable seed of at least 32 bytes, required only when masking is enabled |
| `MODEL_ACL_FILE` | `model-acl.toml` | ACL file in the working directory; optional path override (legacy JSON also supported) |
| `MAX_ATTEMPTS` | `100` | Total attempts, capped at 500 |
| `MAX_ELAPSED_MS` | `3300000` in the example | Overall retry budget |
| `RETRY_STATUSES` | `502,503,504` | Other HTTP statuses retried before output starts |
| `STREAM_RETRY_BUFFER_BYTES` | `1048576` | Maximum buffered SSE bytes before passthrough; valid range 1–67108864 |
| `RETRY_429_ENABLED` | `true` | Independently enable HTTP 429 retries; `false` disables them even if `RETRY_STATUSES` contains 429 |
| `MEMORY_BODY_BYTES` | `2097152` | Keep small replay bodies in memory; larger ones use `BODY_DIR` |
| `BODY_DIR` | `/home/cliproxy/cpa-guard/tmp` | Temporary request-body spool |
| `DEBUG` | `false` | Log safe request-body failure diagnostics; never logs bodies or authorization headers |

Request logs include `remote_ip` (the socket peer without its port), `forwarded`,
`x_forwarded_for`, and `x_real_ip`. Proxy headers retain all supplied values and
are diagnostic metadata, not verified client identities. Both `request` and
`request_body_debug` logs include `api_key`: the first and last four characters
separated by `****`; keys of eight characters or fewer are fully masked as
`****`. Missing, malformed, or ambiguous credentials produce an empty value.
The supported key headers are `Authorization: Bearer`, `X-Api-Key`, and
`X-Goog-Api-Key`; query credentials are never logged.

When diagnosing a `request_body_error`, set `DEBUG=true` and restart cpa-guard.
The next failure emits a `request_body_debug` JSON line containing the underlying
read/spool error plus request-body metadata (length, transfer encoding, and the
configured limits). It does not log the request body, query string, or
authorization headers. Set it back to `false` after diagnosis.

Do not enable high retry counts without accounting for duplicate upstream work and billing. A 503 can arrive after an upstream has accepted a POST, so tool calls and other side effects must remain idempotent at the caller level.

## Model access control

Create `model-acl.toml` in the working directory and restart the service;
no environment variable is required. With the included installer, the path is
`/home/cliproxy/cpa-guard/model-acl.toml` (beside `.env`):

```toml
# Only these keys may use this model.
[models."gpt-4o"]
allow_keys = ["key-for-team-a", "key-for-team-b"]

# Explicitly allow every key (also the default for models not listed).
[models."gpt-4o-mini"]
allow_keys = ["*"]

# Disable this model for every key.
[models."claude-sonnet-4-5"]
allow_keys = []
```

Rules use exact, case-sensitive model names accepted by CPA. Always quote model
names, especially those containing dots or slashes. Models not listed are
allowed by default; an empty TOML file imposes no model restrictions.
Every listed model must have an `allow_keys` array. Comments, multiline arrays,
and trailing commas are supported. Unknown fields, duplicate rules, missing
`allow_keys`, and invalid values prevent startup.

The guard forwards the original key; CPA remains responsible for validating it.
`["*"]` allows any key through the model ACL, including keys not mentioned in
this file, but does not bypass CPA authentication. Clients must send exactly one
credential: `Authorization: Bearer <key>`, `X-Api-Key`, or `X-Goog-Api-Key`.
Missing, conflicting, and query-string credentials receive `401`. A key denied
access to the requested model receives `403` before any upstream attempt.

Protect the file as a secret (for example, mode `0600`, readable by the service
account). `model-acl.toml` and `model-acl.json` are ignored by Git. Restart the
service after changes. If the default file is absent, ACL is disabled and
existing proxy behavior is preserved. An unreadable or invalid default file
prevents startup. To use another location, set `MODEL_ACL_FILE` explicitly;
an explicitly configured file must exist. Remove the default file and leave
`MODEL_ACL_FILE` unset to disable ACL.

For compatibility, files without a `.toml` extension retain the original JSON
format: `{"key-a":["gpt-4o"],"key-admin":["*"]}`. This legacy format is a
**per-key whitelist**: unknown keys are rejected, and an empty object denies all
keys. TOML uses **per-model rules**, with unlisted models allowed by default.

Restricted keys support JSON `POST` requests to `/v1/chat/completions`,
`/v1/completions`, `/v1/responses`, `/v1/embeddings`, `/v1/messages`,
`/v1/messages/count_tokens`, `/v1/images/generations`, `/v1/audio/speech`, and
`/v1/moderations`. Each requires `Content-Type: application/json` and an explicit
nonempty string `model`. Invalid, missing, or ambiguous model fields receive
`400`. Compressed HTTP bodies, query parameters, encoded paths, multipart requests,
and other HTTP routes are denied for restricted keys.
Streaming JSON requests (`"stream": true`) retain normal proxy behavior.

WebSocket upgrades remain available to restricted keys. Each data message must be a JSON object with an explicit lowercase `model`, checked before masking and forwarding. A forbidden model receives a WebSocket `error` event with status `403`; missing or ambiguous model fields receive status `400`. The rejected message never reaches the upstream, and the connection remains available for subsequent allowed messages. Handshake query parameters do not override the model in a message.

With TOML configuration, `GET /v1/models` filters the upstream list, removing
models the current key cannot use while retaining unlisted models. Invalid or
oversized upstream lists return `502` instead of leaking an unfiltered list.
With legacy JSON configuration, restricted keys receive their configured model
names locally; unrestricted keys receive the upstream list.
A key that can access every model can use all upstream routes. For a key with
any model restriction, routes that cannot reliably identify a model are denied.
`/healthz`, `/readyz`, and the optionally enabled `/metrics` remain local endpoints
with their existing access behavior. Route client traffic through the guard to
enforce this policy; direct access to CPA bypasses it.

## Retry only for selected keys

Add a `[retry]` table to the same `model-acl.toml` and restart the service:

```toml
[retry]
allow_keys = ["abc", "def"]

# Optional, independent model access rule:
[models."gpt-6-astra"]
allow_keys = ["abc"]
```

Only the listed keys use the configured retry budget (`MAX_ATTEMPTS`,
`MAX_ELAPSED_MS`, backoff, and `RETRY_STATUSES`). Other keys get one upstream
attempt: the first HTTP response is passed through, and a network failure
returns the guard's `503` error without another attempt or a backoff wait.
The same policy covers both retryable HTTP statuses and network failures.
Successful streaming responses are still never replayed.

`allow_keys = []` disables retries for everyone; `allow_keys = ["*"]` allows
retries for everyone. Omitting `[retry]` retains the existing retry behavior.
A `[retry]` table without `allow_keys` is invalid. Key matching is exact and
supports the same three credential headers as model ACL; missing or ambiguous
credentials do not qualify for a key-specific retry allowance.

Retry permission does not grant access to any model or bypass CPA authentication.
A file containing only `[retry]` configures retries without enabling model ACL;
requests still reach the upstream for their initial attempt. Model ACL, when
configured, is checked first and can reject a request before any attempt.

## Build and test

```bash
make lint
make test
make test-token-quota
make test-sessions
make model
make test-model-race
make build
```

The release workflow publishes architecture-specific archives:

```text
cpa-guard_<version>_linux_amd64.tar.gz
cpa-guard_<version>_linux_aarch64.tar.gz
```

Each archive contains the `cpa-guard` binary with built-in masking, `config.example.toml`, `.env.example`, `mask.example.json`, the installer script, masking documentation, and third-party notices and licenses.

Building requires Go 1.26.8 or later. Model tests compare real inference and JSON/SSE restoration against Magpie commit `609e483ffcad985a6da6674ba3574c87e0ca1489`; their reproducible outputs are stored under `artifacts/`.

The included GitHub Actions run formatting/vet/race and pinned-model parity tests on pull requests and
publish both Linux archives when a `v*` tag is pushed. Server upgrades are performed separately by the operator. The release assets are
compatible with the installer URL layout used by the release workflow.

## Install

The installer keeps state under `/home/cliproxy/cpa-guard`:

```bash
sudo ./cpa-guard-install --version 0.1.0-0
sudoedit /home/cliproxy/cpa-guard/.env
sudo systemctl restart cpa-guard
curl -fsS http://127.0.0.1:8217/healthz
```

It does not read or modify the gateway configuration. The installer only creates the `cpa-guard` subtree, `/usr/local/bin/cpa-guard`, and `cpa-guard.service`.
Port `8217` is plain HTTP for the internal ingress-to-host hop; keep it
firewalled to your ingress/network ranges.

HTTP 429 retries use `RETRY_429_ENABLED` independently of `RETRY_STATUSES`,
including when an existing deployment explicitly configures only 50x statuses.
The retry-key policy, attempt/elapsed budgets, and `Retry-After` handling
(including `RETRY_AFTER_CAP_MS`) still apply. This switch controls HTTP 429 only;
it does not classify rate-limit errors embedded in HTTP 200 SSE payloads.
After retries, Guard replaces the upstream HTTP 429 response body and headers with
the generic error used for key locks, concurrency limits and RPM limits. Clients receive `Too Many Requests`
without a reason or `Retry-After`. Administrators can check the request journal.

### Transient errors inside HTTP 200 streams

For `POST /v1/responses`, cpa-guard also retries an HTTP 200 SSE stream when
`response.failed` or `error` reports `server_is_overloaded` or `server_error`
before output is delivered to the client.
The existing retry-key policy, attempt limit, elapsed budget, and backoff apply.
Initial lifecycle events, `response.metadata`, `keepalive` heartbeats, SSE comments,
reasoning items and their text/summary events, and incomplete `custom_tool_call` /
`function_call` items with matching input/argument deltas are buffered. The limit
is `STREAM_RETRY_BUFFER_BYTES` (1 MiB by default). A retryable error during this
phase discards the buffer and retries without exposing the failed attempt.
Completed reasoning items remain buffered. Tool input/argument completion or a
completed non-reasoning item releases the buffer immediately; text output,
unknown events, malformed payloads, other errors, EOF, or the byte limit also
switch to passthrough. After passthrough starts, the stream is never retried,
preventing replay of tool calls already delivered to the client. Exhausted
attempts return the final original stream, including its HTTP 200 status and
error event. Non-streaming JSON is unchanged.

Reasoning summaries and tool-input deltas appear later because they are buffered.
Increasing the limit allows longer reasoning phases to be retried, at the cost
of additional memory per in-flight request. Responses that cross the limit
switch to passthrough and cannot be retried after that point.

Reproduce the HTTP-chain regression tests with:

```sh
go test -run 'TestCapacityStreamHTTP|TestReasoningStreamHTTP|TestStreamRetryBufferConfigInvalid' -v ./...
```
