# Changelog

Provimux's own changes, newest first. Each release's notes on
[GitHub Releases](https://github.com/ngvoicu/provimux/releases) also list the CLIProxyAPI release it is built on.
To upgrade a Homebrew install: `brew update && brew upgrade ngvoicu/tap/provimux`, then
`brew services restart provimux`.

## v8.1.41-pmx.1 (2026-12-30)

- **CLIProxyAPI v8.1.41.** The base moves from v8.1.40. Claude requests keep a user prompt that shares a text
  block with the current-date reminder. The billing header of a Claude login matches Claude Code 2.1.354:
  each user prompt has its own `cc_prompt_id`, no longer one for the whole conversation, and a Keeper refresh
  repeats the id of its turn. A Claude thread that names an unknown earlier message now gets
  `thread_not_found` instead of a conflict. When a Codex answer completes but its local compaction summary
  fails, the error is returned and the request is no longer repeated on another account. Gemini requests
  translated to Interactions pair every tool call with its result, also when the client sends no ids. An error
  at the end of a stream is still recorded when the client disconnects right after it.
- **Model lists after a new token.** When a login's model list fails, for example with a 401, Provimux waits
  10 minutes before it asks again. It now asks at once when the login gets a new token, from a refresh or from
  signing in again to the same account, and the old error leaves the console when the list arrives.

## v8.1.40-pmx.2 (2026-12-30)

- **Keeper refreshes.** A Keeper refresh may use only the account that answered. When its stream fails with a
  429, 502 or 503 before the first byte, the answer now carries that account's own wait in `Retry-After`.
  Before, a 429 had no `Retry-After`, and a 502 or 503 had none or the recovery time of another account.

No CLIProxyAPI base change (still built on v8.1.40).

## v8.1.40-pmx.1 (2026-12-28)

- **CLIProxyAPI v8.1.40.** The base moves from v8.1.39. When every account for a model is cooling down, the
  429 now states when the first of them recovers, in its `resets_at` and `resets_in_seconds` as well. A login
  keeps the time of its last refresh across restarts, and an older Codex token in memory no longer overwrites
  a newer one on disk. Requests to Google Vertex AI leave out thought signatures that came from AI Studio,
  which Vertex refuses. Audio sent inline to OpenAI's own API takes the form that API accepts, and `<`, `>`
  and `&` in an Antigravity system instruction are sent as they are.
- **Keeper refreshes.** A Keeper refresh may use only the account that answered. If that account runs into its
  limit during the refresh, the error does not carry the recovery time of another account.

## v8.1.39-pmx.1 (2026-12-27)

- **CLIProxyAPI v8.1.39.** The base moves from v8.1.36. It adds Gemini Helium to GitHub Copilot, stops
  repeating login refreshes that cannot extend a token, numbers the events of a Responses stream without
  gaps, and closes the upstream WebSocket when a conversation falls back to HTTP. The new setting
  `min-native-version` is the oldest Claude Code version whose requests pass through as they are.
- **Claude logins.** The prompt id Provimux adds to a request it sends as Claude Code (`cc_prompt_id`) now
  belongs to one account and one conversation. A conversation that is already running gets a new id, so its
  first turn after the upgrade can write its cache again. A Keeper refresh sends the same id, beta list and
  body as the turn it repeats, for the 5-minute and the 1-hour cache.
- **Devin output limits.** The built-in list now carries Devin's own limit for every model. Three models leave
  the 64,000-token placeholder: `ergo-1-0` (131,072), `gpt-6-3-astra` (128,000) and `swe-2-1-priority`
  (65,536). A model that only a login's live list has gets the smallest limit of its variants; a model in the
  built-in list keeps the built-in limit.

## v8.1.36-pmx.2 (2026-12-23)

- **Gemini on OpenRouter costs less.** Provimux no longer adds cache markers (`cache_control`) to requests
  for `google/` and `~google/` models. OpenRouter billed every marked Gemini turn twice, as a cache read and
  as a cache write: in our test on `google/gemini-3.1-flash-lite`, about 43% more than the same turn with no
  cache at all. Markers your client puts in an OpenAI chat-format request stay. Every other model keeps
  Provimux's markers; Claude and Qwen are cached only with them.
- **Cache writes in Responses answers.** When a Responses request is answered through Chat Completions, as on
  OpenRouter, the answer now states the tokens written to the cache in
  `usage.input_tokens_details.cache_write_tokens`, streamed or not. A count of 0 adds no field. Update
  `pi-provimux` to 105.3.2 or newer with this release: where a model has no published cache-write price, it
  counts these tokens at the input price, while older versions count the answer as $0.
- **A stable OpenRouter session.** The `X-Session-Id` Provimux derives now follows the conversation's own
  session id when the client sends one, not the WebSocket connection. A conversation keeps its id, and so
  its upstream, when the socket reconnects or a turn goes over HTTP.
- **Keeper pins for OpenRouter.** `POST /v1/provimux/keeper/responses` can pin a request to the OpenRouter
  API key and the `X-Session-Id` that answered the conversation. The key belongs to an OpenAI-compatible
  entry whose base URL is `https://openrouter.ai/api/v1`. A request that chooses its own route (`provider`,
  `models`, `plugins`, `preset`, `route`, a router model or a variant such as `:nitro`) or has a tool that is
  not a function gets no pin. Nor does an account where a payload rule can write one of those five fields,
  or a `google/` model, which has no markers to prove.

No CLIProxyAPI base change (still built on v8.1.36).

## v8.1.36-pmx.1 (2026-12-23)

- **CLIProxyAPI v8.1.36.** The base moves from v8.1.33. It adds Claude Opus 5.6 and Sonnet 5.6,
  holds less memory during streamed Responses, moves a WebSocket conversation to another account
  after a quota error, and checks a configuration without starting the gateway (`-check-config`).
- **Keeper pins for Moonshot.** `POST /v1/provimux/keeper/responses` can pin a request to the Moonshot
  API key that answered the conversation. The key belongs to an OpenAI-compatible entry whose base URL
  is `https://api.moonshot.ai/v1`. An entry with extra headers or behind a proxy gets no pin.
- **Keeper pins for Codex.** The gateway now reads the request body for its proof once, just before the
  send, because the new base lets go of a streamed body afterwards. After the answer it checks the
  address, credential, workspace and encoding again. A redirect or a failed answer still sets no pin.
- **`models.only-virtual-models` and plugins.** The model catalog that CLIProxyAPI now offers to plugins
  leaves out the models this setting hides, like every other model list.
- **Less memory.** A Codex turn sent over a WebSocket no longer builds its request body twice, which
  matters most for turns with images. After a Claude answer, the record a Keeper pin uses no longer
  keeps the whole request in memory.

## v8.1.33-pmx.3 (2026-12-22)

- **Guarded Responses streams.** Provimux now ends each server-sent event
  with a blank line so clients can process the final event on completed
  and capped streams. A write or flush error prevents the gateway from
  marking the answer as settled.

## v8.1.33-pmx.2 (2026-12-21)

- **API key attribution.** Provimux now generates its host table offline from the
  reviewed providers.dev dataset `ab4293f04233061e`. The same nine hosts map to
  eight providers, including both `api.together.ai` and `api.together.xyz`.
- **Hostname checks.** Forecasts and answer attribution reject non-ASCII hostnames
  before converting letters to lowercase. Unicode lookalikes can no longer match
  a provider's ASCII hostname.
- **Keeper pins.** The authentication code now separates protocol handling, pin
  storage and request execution. New tests exercise concurrent access and lock
  timing under Go's race detector (`-race`).

## v8.1.33-pmx.1 (2026-12-21)

- **CLIProxyAPI v8.1.33.** The rebase keeps configured models' inherited context and output
  limits alongside upstream's suffix-stripped lookup and inheritance of modalities and
  generation methods. The limit rules now live in `provimux_configured_limits.go`.
- **Google AI Ultra.** Provimux reads the held `google-ai-ultra` V3 plan using the same
  21-provider selection as the readings client. It discovers `gemini-helium` and future
  eligible Ultra models automatically, without editing upstream's `models.json`.
- **Ultra alias change.** V3 discovery replaces the rolling name `gemini-flash-lite-latest`
  with the canonical `gemini-3.5-flash-lite`. Update clients to use the canonical name or
  add the following alias to `config.yaml`. The alias stays pinned to Flash-Lite 3.5 even
  when the vendor changes its latest model. Setting `fork: true` keeps both names available.

  ```yaml
  oauth:
    model-alias:
      google-ultra:
        - name: gemini-3.5-flash-lite
          alias: gemini-flash-lite-latest
          fork: true
  ```

  For a legacy flat configuration, use this equivalent `oauth-model-alias` entry instead.

  ```yaml
  oauth-model-alias:
    google-ultra:
      - name: gemini-3.5-flash-lite
        alias: gemini-flash-lite-latest
        fork: true
  ```

- **Live-first discovery.** Native Gemini `generateContent` API keys without configured
  model rows and Claude OAuth logins skip static catalog list calls when they hold a valid,
  complete live list. They load the catalog on demand at cold start, when offline without
  a usable list, or to filter a sparse list.
- **Dispatch checks.** Before the initial send, a `401` retry or stream bootstrap, Provimux
  rechecks the credential, registration epoch, model availability, account identity and
  route. A withdrawn model or replaced account stops the attempt.

## v8.1.25-pmx.4 (2026-12-20)

- **Keeper pins for Responses.** `POST /v1/provimux/keeper/responses` can pin a request to the OpenAI
  API key, ChatGPT login for Codex, or Gemini API key that answered the conversation. Protocol 3
  `GET /v1/models` lists the supported formats in `keeper_pin` for the gateway and each account.
  An OpenAI key and a ChatGPT login can serve the same model on one gateway. The pin checks the
  account, entry and, for a login, the workspace before sending.
- **Codex and Gemini turns.** A Codex turn over HTTP or a client WebSocket can establish a pin
  when the gateway sends upstream over HTTP, including SSE. An upstream WebSocket answer clears
  the conversation's pins. Gemini keys support `generateContent` and `streamGenerateContent`.
  Configured headers rule out a Gemini pin, and conflicting event names or a change of candidate
  invalidate the answer.
- **Billing and cache lifetime.** Responses follows the Messages billing check. A known change
  between plan allowance and usage credits returns `412` before any upstream request. Unknown
  billing still permits a send. Pin records use the longer of the session affinity timeout and
  the cache lifetime stated in the request.
- **Receipt checks.** Guarded Messages, Responses and Gemini streams reject an upstream
  `provimux_answered_attempt` so a provider cannot supply the gateway's receipt.
- **V3 readings.** The Go reader preserves any non-blank source on limits, prices and cache profiles,
  including `litellm` and future sources. The worked examples in `examples.json` now match dataset
  `ae57dc5cfefd7fa6`.

No CLIProxyAPI base change (still built on v8.1.25).

## v8.1.25-pmx.3 (2026-12-17)

- **Google AI Ultra answers name `google-ai-ultra/<model>`:** An answer from a `google-ultra` login and the
  expected entry of its routes now name the providers.dev entry `google-ai-ultra/<model>` where the login's
  executor sends to the Gemini API's host (`generativelanguage.googleapis.com`, https, default port) signed
  with the login's token. A relay, another host or port, http, Vertex's host or a credential that is not a
  login names none, and a Gemini key on that host is still `google`'s. Provimux now also fetches the
  `google-ai-ultra` readings.
- **providers.dev API v3 only:** The readings catalog comes from `GET https://providers.dev/api/v3/meta` and
  `GET https://providers.dev/api/v3/readings/{provider}` (contract 3); the v2 reader is gone. The read-only
  mirror moves in place to `GET /v1/provimux/readings/v3/meta` and
  `GET /v1/provimux/readings/v3/readings/:provider`, and the v2 mirror routes are removed. Console values,
  the model registry's gap fill and Savings read each reading's single `limits.input_window` and
  `limits.max_output`, with no offer fallback. `readings/current.json` is now format 2: a format 1 file
  from an earlier release is refused at start and replaced by the next refresh. Savings still reads saved
  receipts of contract 2 and 3 and writes new ones with contract 3. Over pinned v3 readings the model
  registry is unchanged against v8.1.25-pmx.2.
- **Keeper pin refuses a send once the account's billing flipped:** A Claude subscription can move between
  its plan allowance and usage credits on the same credential. When an answer on the same account and model
  has stated the other billing (`included` ↔ `usage_credits`) since the ordinary answer a keeper quoted, a
  pinned `POST /v1/provimux/keeper/messages` is refused with the reserved `412` before any upstream request.
  Unknown billing on either side sends as before. A guarded keeper answer now carries
  `provimux_billing_mode` (`"included"`, `"usage_credits"` or `null`) beside `provimux_account` on its
  `message_stop` or JSON Message, as that answer's own response headers state it, so a flip that happened
  upstream during idle is reported on that answer, and the next keeper send quoting the same ordinary answer
  is refused with `412`. An upstream terminal or Message that already carries `provimux_billing_mode` is
  rejected like a spoofed `provimux_account`. `.github/provimux/design/keeper-pin.md` says what a client
  does with each stamp.

No CLIProxyAPI base change (still built on v8.1.25).

## v8.1.25-pmx.2 (2026-12-14)

- **Release dates in the console's model answers:** `GET /v8/management/provimux/model-routes` gives each
  model an optional `release_date`: the date providers.dev states for the entries its routes name (a
  reading's `release_date`, else the `released` of its offer), a day (`YYYY-MM-DD`) or a month (`YYYY-MM`)
  as published, never padded to a day. Of several entries the earliest counts, a day before the month that
  holds it. `GET /v8/management/provimux/virtual-models` gives the same field to each name under `others`
  while the only-virtual-models rule applies (the names it holds back, which model-routes does not list).
- **Unchanged without a date:** The key is left out where no entry is named or none states a date, so with
  `models.answered-by: false` both answers stay byte for byte as before. `pui13/openapi.yaml` lists the
  field as optional on `Model` and `OtherName`.

No CLIProxyAPI base change (still built on v8.1.25).

## v8.1.25-pmx.1 (2026-12-14)

- **Synced onto CLIProxyAPI v8.1.25 (covering v8.1.21 through v8.1.25):** Rebased the Provimux patch stack
  and branding layer onto upstream `v8.1.25` (65 upstream commits since `v8.1.20`). Upstream's new opt-in
  options stay as upstream ships them, off unless set: `http-to-websockets` per Codex key and
  `upstream.claude.upstream-request-compression`.
- **Upstream's opt-in Claude request gzip now compresses `/v1/messages`:** With
  `upstream.claude.upstream-request-compression: true`, a `/v1/messages` turn that Provimux observes for
  pi-cache-keeper is compressed like any other Claude request instead of always going out uncompressed.
  A compressed turn is not recorded for a later keeper pin; a turn left uncompressed is recorded as before,
  and a pinned keeper request (`POST /v1/provimux/keeper/messages`) is always sent uncompressed. With the
  option off (the default) nothing changes. `config.example.yaml` says so next to the option.
- **Answered-by reads gzip request bodies:** A Claude turn sent gzip by that option (`/v1/messages` or
  `/v1/chat/completions`) still names its entry and model (`X-Provimux-Entry`, `X-Provimux-Model`) and
  still counts in Savings: the request reader now decodes gzip as it does zstd, to at most 64 MiB, and
  reads nothing from a body that does not decode whole.
- **Upstream's own code now does three things Provimux did itself:** Codex WebSockets use upstream's HTTP fallback
  on a failed dial (it covers the 426 case Provimux handled alone), still sending the request without a
  restored effort update; console model routes use upstream's `RewriteModelForAuth`; and an
  OpenAI-compatible key's model list finds its config entry with upstream's
  `ResolveCatalogOpenAICompatConfig`, the same lookup upstream's registration uses.
- **Codex WebSocket response headers:** Non-streaming replies now carry upstream's handshake headers
  (upgrade headers stripped for HTTP clients), except after a Provimux effort rebuild, where streaming
  replies already carried none.
- **Tests:** New regression tests pin a plugin's own stream past its own chunk interceptor (it names no
  account), Codex's Persistent effort (`"disabled"`) carried through continued conversations with and
  without `http-to-websockets`, and the keeper, gzip and answered-by cases above, through the gateway
  with the option on and off. The source-pinned review lists name v8.1.25's new registry readers, and the
  native model list parity test no longer fails when a run crosses a second boundary.

[CLIProxyAPI changes from v8.1.20 through v8.1.25](https://github.com/router-for-me/CLIProxyAPI/compare/v8.1.20...v8.1.25)

## v8.1.20-pmx.2 (2026-12-11)

- **Authenticated read-only `providers.dev` v2 readings mirror:** Added `GET /v1/provimux/readings/v2/meta`
  and `GET /v1/provimux/readings/v2/readings/:provider` serving the gateway's held validated raw snapshot
  (20 default providers, zero outbound HTTP on mirror requests, immutable deep-copied `RawAsset` payloads),
  lossless disk raw-byte preservation on `current.json` (preserving the 64 MiB logical wire cap with a
  160 MiB serialized cap, rejecting non-UTF-8 ETags in `validator()`, and weakening strong validators on
  legacy disk copies until the first successful online refresh), quote-aware RFC 9110 weak `If-None-Match`
  (`304` omitting `Content-Type` per Go `net/http`), Home-mode heartbeat bypass scoped strictly to those two
  registered GET routes, `Cache-Control: no-store` on all mirror errors (including `401`, `403`, and `406`),
  and design documentation in `.github/provimux/design/prices-and-cache.md` §6.4.
- **Save-time validation for off-loopback `access.allow-unauthenticated: true`:** Management config saves
  (`ConfigV8` and `PutConfigYAML`) now fail closed with HTTP `422 invalid_config` before writing when
  enabling or moving `allow-unauthenticated: true` onto a non-loopback `server.host`, leaving existing
  hand-edited configs editable without lockout.
- **Internal layer modularization:** Pure same-package splits across Provimux-owned Go files and tests
  (session routing, affinity persistence/snapshots, key lists, same-account retry, readings, and savings
  queries) with zero behavior change.

No CLIProxyAPI base change (still built on v8.1.20).

## v8.1.20-pmx.1 (2026-12-11)

- **Synced onto CLIProxyAPI v8.1.20 (covering v8.1.18, v8.1.19, and v8.1.20):** Rebased the Provimux
  patch stack and branding layer onto upstream `v8.1.20` (24 upstream commits since `v8.1.17`).
- **Plugin-bytes attribution ahead of host Responses compaction:** Kept the plugin-bytes attribution mark
  ahead of upstream's new host Responses compaction path in the plugin host so responses produced via
  host compaction continue to attribute correctly.
- **Google AI Ultra (`google-ultra`) executor classification:** Classified upstream's new `google-ultra`
  (Google AI Ultra) executor alongside AI Studio as the gateway's own built-in executor, so its answers
  name the account with no `providers.dev` entry yet until its wire requests are mapped and verified, and
  updated route and registry inventories (`GET /google-ultra/callback` and v8.1.20 registration/read paths).
- **Carried post-`v8.1.17-pmx.2` fixes from `main`:** Includes the fail-closed Devin fast-mode note in
  `answered-by.md` and the `deltas_test.go` atomic measurement window race fix.

[CLIProxyAPI changes from v8.1.17 through v8.1.20](https://github.com/router-for-me/CLIProxyAPI/compare/v8.1.17...v8.1.20)

## v8.1.17-pmx.2 (2026-12-09)

- **Protocol-3 confirmation across keep-alives and receipt-gated history:** Preserves confirmed
  `AuthStatement` tracking on negotiated protocol-3 requests even after a keep-alive flush commits HTTP
  response headers (without modifying committed headers), and skips header-commit answered-history notes on
  negotiated HTTP calls so answered history is recorded once across Claude, keeper, OpenAI Chat/Completions,
  and Responses JSON and SSE handlers only after a non-empty receipt is written.
- **Fail-closed protocol-3 rejection on unsupported routes:** Rejects protocol-3 negotiation with HTTP 406 on
  the `/v1beta` route group (`GET /v1beta/models*`, `:generateContent`, `:streamGenerateContent`,
  `:countTokens`, and `/v1beta/interactions`) and `POST /v1/messages/count_tokens`, including isolated direct
  handler mounts, keeping HTTP 401 auth checks ahead of 406 and leaving unnegotiated requests unchanged.
- **Duplicate-key hardening for protocol-3 receipts:** Strips every top-level occurrence of reserved receipt
  and Responses WebSocket Provimux fields instead of only the first key, and scans all top-level `"type"`
  members when filtering upstream Claude SSE, OpenAI Chat SSE, Responses SSE, and Responses WebSocket frames.
- **Protocol-3 receipts for Responses `max_output_tokens` incomplete terminals:** Holds `response.incomplete`
  SSE frames and gates negotiated Responses WebSocket completion forwarding and stream settlement so an
  error-free incomplete reply with a single `incomplete_details.reason` of `"max_output_tokens"` settles and
  emits `provimux.answered_attempt`, leaving other incomplete reasons, embedded errors, conflicting duplicate
  keys, and completed/done/failed behavior unchanged.
- **Bounded request body decompression defaults:** Applies a 64 MiB fallback decompressed limit (returning
  HTTP 413 on overflow) when `server.max-request-body-bytes` is unset or non-positive, configures zstd decoding
  with concurrency 1, low-memory mode, and an 8 MiB max window, and joins repeated `Content-Encoding` headers
  while capping chained non-identity layers at 2 without falling through to raw JSON.
- **Strict Devin expected-entry gating:** Enables `devin/<model>` expected entries for Devin OAuth credentials
  only when the resolved live endpoint matches the default Devin host with HTTPS/default-port validation,
  explicit fast suffixes (`-fast`, `(fast)`, `(<level>-fast)`, `:fast`, `:<level>-fast`) are absent from the
  raw upstream model name, and every standard non-fast wire variant (standard levels, catalog thinking levels,
  and budget-conversion boundary budgets) resolves to the same catalog entry model; other unenabled providers
  continue returning empty expected entries.
- **README and branding docs updates:** Applies a plain-words pass to `.github/README.md`, updates model-list
  references from retired query parameters and contract 2 to negotiated protocol 3 (adding `Restarts` to the
  console page lists and aligning per-key session-affinity scoping notes), documents Savings v2 per-receipt
  conditional rates and `valuations.{charged,reference,listed}` covered sums, adds the Homebrew `etc/readings`
  path to uninstall instructions, clarifies screenshot alt text, and refreshes the social preview image.

## v8.1.17-pmx.1 (2026-12-06)

- **Synced onto CLIProxyAPI v8.1.17 (55 upstream commits since v8.1.15, including v8.1.16):** Rebased the
  Provimux patch stack and branding layer cleanly onto upstream `v8.1.17`.
- **Antigravity reliability and catalog discovery:** Includes discovered Antigravity models in v8 model
  definitions, skips warm registry replacement and cold auto discovery in the lazy Antigravity catalog,
  preserves thinking configuration, thought-signature ownership, and per-ID hierarchy isolation across
  failovers, refreshes expiring tokens before direct `loadCodeAssist` credits probes, uses status-aware
  TOS/429 capacity parsing, and hardens structured output, compaction validation, and response normalization.
- **Auth, cooldowns, and stream lifecycle:** Projects registry states across all cooldown updates, clones
  model states and quota before reconciliation, preserves credential lockouts, syncs post-refresh stream
  auth while avoiding `empty_stream` cooldowns on canceled stream bootstraps, records transient refresh
  failures, and auto-disables Claude credentials on `account_on_hold` OAuth refresh errors.
- **Copilot and Codex updates:** Persists Copilot Fusion continuations to Home KV, holds response terminals
  until bindings are published, preserves numeric tool schemas on OpenAI Responses models, filters
  `codex_app` `automation_update` on the Grok Responses route, and completes Codex request header
  passthrough for HTTP and WebSocket connections.
- **Routing, registry, Claude, and plugin capabilities:** Prefers explicitly registered `auto` model aliases,
  deduplicates per-client `ModelRegistry` registrations, aligns Claude `x-claude-code` header casing/order
  and passthrough `User-Agent` fallback, exposes terminal WebSocket Antigravity 403 frames and nested
  `retry-after` reconciliation, adds configurable KV store sync mode and TTL refresh threshold, allows
  plugin-managed compaction summaries and upstream-metered usage, and tightens Gemini/Interactions schema
  and multimodal function-response handling.
- **Provimux Savings parity and invariant guards:** Restores single failed Savings v2 receipt settlement
  when a client cancels a stream before handoff after an executor already published a failure record,
  extends the `only-virtual-models` K5 registry writer check to cover `ReplaceClientModelsWithCandidates`
  and `setClientModelCandidatesLocked`, and aligns registry/session source inventories and `auto` reach
  proofs with `v8.1.17`.

[CLIProxyAPI changes from v8.1.15 through v8.1.17](https://github.com/router-for-me/CLIProxyAPI/compare/v8.1.15...v8.1.17)

## v8.1.15-pmx.2 (2026-12-05)

- **Single `providers.dev` `/api/v2/readings/{provider}` catalog reader:** Provimux fetches `/api/v2/meta`
  and `/api/v2/readings/{provider}` once in the background and caches them atomically in
  `readings/current.json`, retiring v1 `/api/v1/entries` paging, `figures.json`, and `published.json`.
- **Conditional Savings v2 receipts with full v1 history preservation:** Live turns settle against the exact
  dispatch snapshot and active pricing regime (context-size thresholds, billing mode, service tier, UTC
  window, and inherited subscription reference rates), preserving Claude omitted-vs-zero write-token counts,
  cross-day UUID conflict protection, bounded outage queueing with HTTP 503 reporting, bounded memory-only
  recording when persistence is disabled, and stable regime-aware `row_id`s alongside existing Bolt v1 daily
  history.
- **Negotiated `gateway_protocol: 3` and clean native `/v1/models`:** Clients sending `X-Provimux-Protocol: 3`
  receive per-account forecasts on `GET /v1/models` and request-scoped `provimux.answered_attempt` receipts
  across JSON, SSE, and WebSockets; unnegotiated `/v1/models` matches stock CLIProxyAPI native serializers
  with `"contract": 2` and legacy `include=accounts`/`include=entries` views removed.
- **Virtual models and console cutover:** `models.only-my-names` is renamed to `models.only-virtual-models`
  (startup and management writes reject the retired key clearly naming the replacement), management exposes
  `GET /v8/management/provimux/virtual-models`, `PUT /v8/management/config/models/only-virtual-models`, and
  `readings` status on `GET /v8/management/provimux/model-lists`, and retired
  `GET /v8/management/provimux/live-lists` is removed (pair with `provimux-ui v1.29.5-pmx.2`).
- **Cleaner upstream sync footprint:** Eliminated the last `//go:linkname` directive and relocated
  `ProvimuxPreparedModel` into the pre-branding owner stack so the owner layer builds cleanly on its own.

## v8.1.15-pmx.1 (2026-12-04)

This release is built on CLIProxyAPI v8.1.15 and includes the changes from v8.1.14.

- **Claude cloaking follows the current Claude Code handshake.** The TLS ClientHello offers X25519MLKEM768,
  cloaked requests use per-credential UUIDv4 session IDs, and Claude HTTP 429 responses forward
  `anthropic-ratelimit` headers to callers.
- **Claude cache retention can be set per credential.** `cloak.cache-ttl` accepts `1h` or `5m`, and an ordinary
  request with explicit five-minute cache markers keeps that TTL. When `cloak.cache-ttl` is unset, Provimux
  falls back to five-minute retention after Anthropic confirms usage credits for that account. An explicit
  `1h` or `5m` setting remains effective on usage credits.
- **WebSocket disconnects and stream endings are handled more reliably.** Terminal WebSocket closes wait for
  active writes. Fragmented terminal SSE events are buffered across chunks, and early cancellation reconciles
  terminal results already delivered to the caller.
- **Bound Antigravity requests stay on the committed credential.** Retries keep the original upstream error
  if the bound credential cannot be dispatched. Credential metadata saves preserve live authentication state,
  including concurrent OAuth revocations and token rejections.

[CLIProxyAPI changes from v8.1.13 through v8.1.15](https://github.com/router-for-me/CLIProxyAPI/compare/v8.1.13...v8.1.15)

## v8.1.13-pmx.3 (2026-12-04)

- **pi-cache-keeper can pin a Claude refresh or summary to the account that last answered.** Send
  `POST /v1/provimux/keeper/messages` with `X-Provimux-Keeper-Pin`. Provimux checks the quoted account
  against the last completed answer and verifies the quote before sending the request.
- **A local refusal costs nothing.** When Provimux cannot honor the pin, it returns HTTP 412 with
  `provimux_keeper_pin_refused` before making an upstream model request.
- **Successful replies identify the account that served the request.** Read the `"provimux_account"` receipt
  in the completed JSON Message or the terminal `message_stop` event of the stream.

## v8.1.13-pmx.2 (2026-12-04)

- **A changed thinking level carries forward on Codex WebSocket continuations.** This fixes later turns
  reverting to the request-level setting when Sign in with ChatGPT or the model requires Provimux to remove
  `configuration_update` items. The records last for the upstream socket's lifetime. A parent outside the
  latest 16 answers, or answered on another socket, uses the request as before. Steering carries the update
  to the next explicit continuation. A response the provider starts on its own keeps the provider's level.

## v8.1.13-pmx.1 (2026-12-04)

- **Existing conversations pick an account again once after upgrading from v8.1.8-pmx.5 or earlier.** The first
  start skips the old session-affinity snapshot because bindings now belong to individual client keys. Each
  conversation is routed afresh at its next message, which may miss a warm prompt cache if it lands on a different
  account. Snapshots written by this version are restored on subsequent restarts.
- **A session-route release token expires with its binding.** When a binding is removed or expires, its `expect`
  token ends, even if another alias still has a binding. Using that stale token returns HTTP 409 and leaves any
  later binding in place.
- **Decisions respects only-my-names and identifies the account that answered.** `POST /v1/decisions` rejects
  names disallowed by only-my-names before sending the request upstream. Successful responses identify the account
  that answered and include `X-Provimux-Entry` when Provimux knows which providers.dev entry received the request.
- **Live model-list refresh waits for the providers.dev refresh to finish** before the refresh loop returns.

CLIProxyAPI changes since v8.1.8

- Decisions routes by model capability and advertises support to clients including Pi. Copilot adds non-streaming
  Decisions and replaces its Auto model with Fusion tiers.
- Per-credential model alias edits apply immediately. The management API can release session-affinity bindings,
  and `session-affinity-rebind-on-models` controls rebinding for individual models.
- CLIProxyAPI itself now provides Devin's `model-level-cooling` setting. It cools the affected model after a
  quota-exhaustion response and keeps cooldowns scoped during configuration reloads and credential refreshes.
- Provider fixes cover Codex WebSocket errors and GPT-6 token estimates, Claude tool streaming and login plan
  metadata, Gemini tool calls and responses, Kimi stream endings, and Antigravity thinking, compaction, and failover.

[CLIProxyAPI changes from v8.1.8 through v8.1.13](https://github.com/router-for-me/CLIProxyAPI/compare/v8.1.8...v8.1.13)

## v8.1.8-pmx.5 (2026-12-02)

In plain words:

- **"Unknown" only where a payload rule can really change the cache.** Since pmx.4, one payload rule that could
  touch a cache field made every model's cache lifetime "unknown" (`adds: null`), whatever the rule was for. On a
  gateway with the common rule that gives Meta's Muse models a 24-hour retention, every Claude and GPT account said
  "unknown", so Pi showed no cache countdown, sent no refresh and no summary, and declared no lifetime.
- **What changes:** a rule that names a protocol on each of its model entries now makes "unknown" only the accounts
  whose requests can go out under one of those protocols. With the Muse rule limited to Meta's protocol, a Claude
  login within its plan states the 1-hour cache again, and an Anthropic key, a Codex login and an OpenAI key state
  that Provimux adds nothing.
- **To narrow a rule, give it a protocol.** A rule limited only by model names still makes every account
  "unknown", as in pmx.4: the gateway accepts and rewrites model names in more ways than a list can foresee.
- **What stays unknown:** every account a rule's protocol can reach (in the example, the Meta accounts, on every
  model; Provimux does not state the rule's own value); every account under a rule with an entry without a protocol,
  a rule with no model entry, or a match-all wildcard without a protocol; and, under any such rule, the accounts of
  a kind whose request paths are not all proven yet: Gemini, Vertex, AI Studio, Kimi, xAI, Antigravity, Copilot,
  Devin, and accounts served by a plugin.
- **A statement is as fresh as the list it was read from.** After a configuration change, read the list again. A
  reload commits the new configuration a moment before it replaces the executors, so for that instant a list can
  state the new configuration while a request still leaves under the old one.
- **Needs:** nothing new; pi-provimux and pi-cache-keeper read the statement per account row as before.

In detail:

- **`adds` is the account's own statement only where no cache-reaching rule can apply to any of its requests**
  (`/v1/models?include=entries` and the console's model routes alike; the same on every model of the account). A
  rule still reaches the cache by its path, exactly as in pmx.4. It cannot apply where every model entry of it names a
  protocol that the account's executor never passes, compared by the executors' own selector (case and surrounding
  space aside, as they compare). The executors' protocols, proven on the wire per request path: the Claude
  executor's accounts (a Claude login, an Anthropic key) `claude`; Codex (login, key, WebSocket) `codex`,
  `openai-response` for a compaction, `openai` for an image request; OpenAI-compatible keys `openai`,
  `openai-response` for a compaction; Meta `meta`. A test reads the executors' source and fails when one of these gains a call with
  another protocol or reaches another executor.
- **The statement is computed from the committed configuration.** A test reads the executors' source with its types
  and follows every function and method a listed kind's executor reaches: a call that applies payload rules with a
  protocol outside the kind's set, one whose protocol the source does not tell, or a value of another executor
  fails it.
- **A note on rules with no model entry:** they stay `null` everywhere, as before, although the executors apply
  such a rule to no request today.

## v8.1.8-pmx.4 (2026-12-02)

In plain words:

- **Provimux no longer hands out its own prices or limits.** Clients read providers.dev's values through the new
  model list, which names the providers.dev entry each model is served as. The old list format (contract 1) is gone.
- **Savings follows introductory prices and prices each request once, when it is answered.** A request whose price
  was not known at that moment stays unpriced; it is never guessed later.
- **A route says "unknown" where a payload rule can change the cache,** instead of promising a cache lifetime the
  rule could override.
- **On Claude usage credits Provimux adds no 1-hour cache,** as Claude Code does; the hour comes back once the
  account is within its plan again.
- **Needs:** pi-provimux 105.0.13 or later and pi-cache-keeper 0.12.1 or later to read providers.dev's values
  through the new list. pi-provimux 105.0.12 still works with this release and keeps its own earlier values.
- **Upgrade:** `brew upgrade provimux`, then `brew services restart provimux`; for Pi,
  `pi update --extension npm:pi-provimux`.

In detail:

- **Tools read contract 2 only:** pi-provimux and pi-cache-keeper read providers.dev by the entries Provimux names.
- **`GET /v1/models?include=entries` (contract 2).** Each account row gains `expected`, the entry Provimux expects
  for the model on that account where nothing between the route and the wire can change it (`null` otherwise: a
  payload rule that can reach the model, a second signer or a `Host` header, an upstream WebSocket, a pool, a request
  that sends no model, and the executors that choose per request), and `adds`, what Provimux adds to an ordinary
  conversation turn (`{"cache.retention": "1h"}` where the executor's own decision gives the account Claude Code's
  fingerprint and its disguise is on: a Claude OAuth token, or a `claude-code-cli` fingerprint profile on the account or on the configured
  key its token matches, Kimi's Claude-format requests included; never to a probe, a title helper or a subagent
  without the 1-hour opt-in). The answer says `"contract": 2`. It passes no price,
  lifetime or limit: a tool reads them from providers.dev by the entries named. The console's routes
  (`/v8/management/provimux/model-routes`) carry the same two keys. `adds` is `{}` where Provimux adds nothing and
  `null` where that is unknown (below). Reading the list moves no routing. A Devin answer is named by its
  providers.dev listing row (R3), in contract 2 and in `X-Provimux-Entry`, never by Devin's catalog.
- **On Claude usage credits, no added hour, as Claude Code.** A Claude login (Claude Code's fingerprint) gets the
  1-hour cache on its ordinary turns only while it is within its plan. When Anthropic's answer says the account draws
  on usage credits (`Anthropic-Ratelimit-Unified-Status: rejected` with an overage status `allowed` or
  `allowed_warning`), its next turns go out with no ttl of Provimux's (Anthropic's 5-minute default), streamed or not,
  and its `adds` is `{}`; the next answer within the plan (`allowed` or `allowed_warning`) brings the hour back.
  Any other answer, a refusal included (`org_spend_cap_reached`, `rejected` without credits, an unknown status),
  changes nothing; until the first such answer nothing changes. Answers to `count_tokens` count too. The state is
  per account the token bills to (a one-way fingerprint of the token), so a login and a key with the same token share
  it and a new token starts fresh. A route whose configuration sets its own credential header (`Authorization`,
  `X-Api-Key`, ...) takes no part and keeps the hour, as before. One log line when an account enters or leaves credits.
- **With cloaking off, no added hour.** The hour is part of Claude Code's disguise: on an account with cloaking off
  (`cloak` mode `never` or `uncloak`), Provimux adds no hour to any request, whether or not the client placed its own
  cache markers, and its `adds` is `{}`. Before, such an account got the hour only on a request without markers of
  its own. Default cloaking is unchanged.
- **`adds` is `null`, unknown, where a payload rule can reach a request's cache fields:** Claude's `cache_control`
  or its ttl, and OpenAI's and Codex's `prompt_cache_options` (`ttl`, `mode`), `prompt_cache_retention` or a
  breakpoint's marker (matched as whole path components, so `metadata.throttle_group` is none; read conservatively
  otherwise, a colon-prefixed path included, whatever models the rule is limited to),
  on every account. Such a rule runs last and can write a lifetime the client never asked for: an override of a
  Codex key's `prompt_cache_options.ttl` to `30m` sends 30 minutes where the client asked for 12 hours. `{}` keeps
  meaning that Provimux adds nothing. A tool takes `null` as unknown, and refuses a paid action on it.
- **Where `adds` states the hour, it is what Provimux adds to the breakpoints that carry no ttl.** With no payload
  rule in the way, it never states an hour Provimux will not add, but a ttl the client wrote can still change what
  the body carries: with the default cloaking, a client's own `5m` on its first tool left both listings saying `1h`
  and the wire with no hour at all (the known limitation below).
- **Known limitation: a client's own ttl.** Claude Code's disguise replaces the client's cache marker on the first
  user message and on the system blocks it moves (on a legacy reminder model such as `claude-sonnet-4-6` the system
  marker is lost), and a 1h after a breakpoint without the hour is cut to 5 minutes (design 5.2). Unchanged in this release; a fix is planned.
- **Contract 1 is removed.** `GET /v1/models?include=figures` and `GET /v8/management/provimux/figures` are gone with
  everything that existed only for them: the figures record (prices, cache prices worked out from rules,
  `other_rates`, `rely_on_s`), the second name of each answer kept for it, and the reading of pmx.3's disk copy (it
  is ignored with one warning and replaced by the next fetch). `include=figures` is now an unknown value and is
  ignored. `include=accounts` is again the owner patches' plain account list (provider, kind, priority, and an API
  key's host): it carries no marker, no `answered` and no value, and is no source of values. The accounts with
  their markers and what their answers named are contract 2's (`include=entries`).
- **Every provider the request map can name is fetched.** The entries and listings of `deepseek`, `moonshotai`,
  `mistral`, `groq`, `cerebras`, `fireworks-ai` and `togetherai` join the twelve, and each summary is held exactly
  as providers.dev gave it. The disk copy (`model-lists/figures.json`) has a new schema.
- **Model lists tell only published values.** What a client is told of a model's window, output limit, reasoning
  levels and kinds of input comes from the entries its routes name, by providers.dev's rules, in every format: the
  Claude format (`max_input_tokens`, `max_tokens`), Gemini (`inputTokenLimit`, `outputTokenLimit`,
  `supportedInputModalities`), the Codex client catalog (`context_window`, `max_tokens`, `supported_reasoning_levels`,
  `input_modalities`), Grok Shell (`context_window`, `reasoning_efforts`) and the console's routes. Where none is
  named, or where any account that serves the name names none, the value is unknown: `null`, no level, or left out.
  No bundled catalog value, vendor value, Home value or default (the Claude format's 200,000 and 64,000) is told
  any more, and neither is an operator's own window: a `max-context-length` in the config (`oauth-settings`, or a
  key's own model) is not told to clients; it still shapes the requests sent upstream. What is sent upstream is unchanged: the catalog, the vendor's list and providers.dev's
  listing still shape requests as on pmx.3.
- **Savings prices each row by the entry its answers named,** at the price providers.dev publishes for it, a cache
  write at the lifetime the usage reports (5 minutes, 1 hour, and OpenAI's 30 minutes and 12 hours); only a write of
  no reported lifetime takes the default write price, and a lifetime the entry publishes no rate for is unpriced. OpenRouter's list is no longer
  downloaded, ids are no longer rewritten to find a price, and no rate stands in for a missing one: such a row is
  unpriced, and each unpriced model says why (`unpriced_reasons`). Days recorded before keep their counts; their
  OpenRouter prices are no longer used.
- **Savings counts an introductory price until its end.** Where providers.dev publishes one (`pricing.introductory`,
  e.g. Gemini 3.8 Flash at 0.75 and 3.75 before 1 January 2027), a request answered before its list date is priced at it, not at the
  list price. It states no cache price, so such a row with cache reads or writes is unpriced until then. Provimux's
  reader is tested against providers.dev's worked examples of its reading rules. Each request is
  priced at the instant it was answered, in UTC: a day across a price change (an introductory price's end, a
  `next_change`) counts each request at the price of its own side, whenever the day is saved. A request's price is
  decided once, when it is recorded, from the summary held then: a later summary (a refresh that has dropped an
  elapsed change, a change published after the answer) moves no price, and a request answered before the gateway held
  providers.dev's summary for its entry stays unpriced for good (only the requests of the minutes before the first
  summaries are held after a start). Days recorded without prices are no longer valued with today's list:
  `floating_requests` is always 0 and a model's price basis always `recorded`.
- **The console's login details say what their values are for.** Each model of
  `/v8/management/provimux/model-lists?auth_index=…` carries `"values_for": "requests_sent_upstream"`: its limits,
  modalities and levels are the vendor's list or the built-in catalog the gateway uses for the requests it sends, not
  providers.dev's values and not the model's limits.

## v8.1.8-pmx.3 (2026-12-01)

In plain words:

- **Removing the last client key now shuts everyone out.** Before, an empty key list let anyone in.
- **Running without client keys is a choice, and only on this machine:** it needs
  `access.allow-unauthenticated: true` and a gateway that listens on localhost only.
- **The config and credential files are private to their owner.** Other users of the machine can no longer read
  them.
- **If you installed Provimux before, run this once:** `chmod 600 "$(brew --prefix)/etc/provimux.conf"`.

In detail:

- **Removing the last client key shuts out everyone.** CLIProxyAPI treats an empty `access.api-keys` as "no
  authentication", so removing the last key opened the gateway to everyone who could reach it. In Provimux an empty
  list refuses every request (401), at start and as soon as a saved config is reloaded, and the log says so. Removing
  one key still shuts out only that person.
- **No client keys only on purpose, and only on this machine.** `access.allow-unauthenticated: true` answers requests
  without a client key. It is checked once, at start, against the address the gateway really binds: only a loopback
  one (`127.0.0.1`, `::1`, `localhost`); on any other, the default included, the gateway refuses to start and says
  why. A reload that changes it keeps the running value and logs that it needs a restart. `server.host: "::1"` now
  starts (it failed with "too many colons in address").
- **A Home node stays off the network unless told.** It answers requests without a client key, so it refuses to
  start on a listener other machines can reach unless `home.allow-lan: true` (`-home-allow-lan` with `-home-jwt`).
- **The start says when the gateway listens on every interface** (the default, `server.host: ""`), and how to keep it
  to this machine. The default itself is unchanged.
- **The config is owner-only.** Provimux sets the config file to 0600 at every start and every save, with a line in
  the log when it changed the mode, and an error that says how to fix it when it cannot; the Homebrew formula creates
  it 0600. A new auth folder is created 0700, and at start the login and state files Provimux writes there (`*.json`,
  `kv.db` and its affinity files, `provimux-answered.v1`) are set to 0600; other files there keep their modes. A
  config from an earlier install may be readable by every user of the machine until Provimux next starts; fix it now
  with `chmod 600 "$(brew --prefix)/etc/provimux.conf"`.
- **The template ships no client keys.** `config.example.yaml` has an empty `access.api-keys` and a commented line
  that shows the form, in place of the three placeholders `your-api-key-1` to `your-api-key-3`, one of which left in
  place kept the API off ("Example API key detected"). The install steps ask for a management key and at least one
  client key of your own, and end with a model-list request that has to succeed.
- **The README covers upgrading and removal:** `brew upgrade` with `brew services restart` and what the restart's
  drain does, and a request that proves the service answers; what an uninstall leaves (config, console, model
  lists, service log, logins and history in the auth folder), where, what is Provimux's alone to delete, and how
  to tell whether another install shares the rest; and how to give Provimux an auth folder of its own.
- **Homebrew 6.0.12 or newer.** The formula's install steps need it; an older Homebrew now stops with that message
  before installing anything, in place of `undefined method 'unless_path_exists'`.
- **Docker, Compose and the release archives start as written.** The Docker steps make `config.yaml` from the
  image's template before the first `docker run` (without it Docker mounts an empty folder and the gateway stops),
  and say that the console in a container needs `management.allow-remote: true`. `docker-compose.yml` runs
  Provimux's own image, `ghcr.io/ngvoicu/provimux:latest`, in place of upstream's, and builds from
  `.github/provimux/Dockerfile`. The release-archive steps go on past the download: copy the template, set the
  keys, start, and check `/v1/models`.
- **The console is local by default, and the README says so:** from another machine its page opens but the sign-in
  is refused until `management.allow-remote: true`.
- **The READMEs in a release archive keep their links.** Their images and documents point at the release's files on
  GitHub, `../LICENSE` at the archive's own `LICENSE`, and the release fails when a link names no file.
- **The SDK guides** (English and Chinese) use the `/v8` module path, public packages only, and the current
  executor and translator signatures, and say how to embed Provimux rather than upstream CLIProxyAPI (a `replace`
  to `github.com/ngvoicu/provimux/v8`).
