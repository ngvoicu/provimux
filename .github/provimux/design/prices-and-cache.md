# Entries from providers.dev, named to tools

What the code does. Provimux holds providers.dev's entry summaries, exactly as `GET /api/v1/entries` gives them, for every provider its request-to-provider map can name (6.1), and those providers' listings. It fetches them in the background, in the round that fetches the listings, and keeps a disk copy; nothing a client asks for waits for it. Every answer names its own entry (`answered-by.md`).

Since the owner's rule of 2026-12-01 ("clients read providers.dev as is", providers.dev's `docs/design/clients-read-as-is.md`), Provimux gives tools **identity, not values**:

- **Contract 2**, `GET /v1/models?include=entries` (5.2): per model and account, the entries the caller's answers named, the entry the gateway expects where its routing leaves no doubt, and what the gateway adds to a request. No price, lifetime or limit: a tool reads those from providers.dev by the entries named, by providers.dev's reading rules (<https://providers.dev/docs/api/#reading>). It is the only contract: tools read it and nothing else.
- `GET /v1/models?include=accounts` (5.1) is the owner patches' plain account list, not a source of values.

Contract 1 (`include=figures`, `GET /v8/management/provimux/figures`, the figures record worked out from the summaries, with its own `rely_on_s` rule) was removed before the first release with contract 2 (the owner's decision of 2026-12-02: no frozen old format), with everything that existed only for it.

Provimux's own readers take the summaries as they are, by the same rules (4.0): the window, output limit, levels and kinds of input a model list tells a client, and the prices Savings counts a row at. `models.published-lists: false` turns the requests, the held summaries and listings, and every value read from them off.

The contract is `prices-and-cache/openapi.yaml`, with the example files beside it. Section 4 says what is held and how Provimux reads it, section 5 the lists, section 6 how an answer's entry is found and how the summaries are fetched and kept, section 7 the known limits.

## 4. What is held, and how it is read

### 4.0 The summaries as received, and Provimux's own readers

Each summary is held byte for byte as `GET /api/v1/entries` gave it, keyed by its `ref`, when it names its own provider and model (`ref` is `provider/model`) and its provider is one the request asks for. Nothing is renamed, dropped or worked out in what is held. The listings of the same providers are held the same way (`model-lists.md` 4.2).

Provimux reads them by providers.dev's reading rules and by nothing else: a value is never taken from another entry, another source or a model's name, and null stays null.

| Reader | What it reads | Rules |
|---|---|---|
| What a client or the console is told of a model: the Claude-format list's `max_input_tokens` and `max_tokens`; the Gemini-format list's `inputTokenLimit`, `outputTokenLimit` and `supportedInputModalities`; the Codex client catalog's `context_window`, `max_context_window`, `max_tokens`, `supported_reasoning_levels` and `input_modalities`; the Grok Shell list's `context_window` and `reasoning_efforts`; the console's `model-routes` limits and reasoning, per route and per model | the entries a model's routes name: for each account that serves it, in the order they are tried, the entries the caller's own answers from it named (the console: every key's), else the one the gateway expects (5.2); `safe.input_window.value`, `safe.max_output.value`; where one is null, the listing row of the entry (`max_input`, else `context_window`; `max_output`); `reasoning`, `input_modalities` of the row | R2, R7, R8: the smallest limit, unknown where one states none; levels and kinds of input only where all agree. **An account that may serve the name and names no entry makes every value of the name unknown**: it states none. No entry: null, an empty level list, or the field left out where the format has no null. Never the catalog's value, the vendor's list's, an operator's window setting, Home's, or a default (the 200,000 and 64,000 of the Claude format are gone). Home holds no providers.dev entry, so a Home list tells none of these. |
| Savings (`savings/02-prices.md`) | the entry each row's answers named: `price_at_publication.rates` (`text.input`, `text.output`, `text.cache_read`, `text.cache_write` by lifetime), `next_change` at its instant, `pricing.billing` | rows 6, 7 and 10; R4, R5. No entry or no price: the row is unpriced. |
| An answer's entry from a Devin request id (6.1) | the Devin listing's row whose `id`, `aliases` or `variants` is the id sent, and its `entry` | row 3 |

The catalog, the vendor's live list and, where both leave a field empty, providers.dev's listing of a login type (`model-lists.md` 13.5) still decide which models a login offers and shape the requests the gateway sends, as on pmx.3: the thinking pipeline's levels, an executor's default output limit (a learned model whose vendor states no output limit is sent its listing's `max_output` as `max_tokens`). None of these is told to a client as a model's value (`model-lists.md` 13.6).

### 4.1 Never stated as fact

| Never | Because |
|---|---|
| A documented lifetime without the word | it was not measured |
| A reference price as what a subscription account costs | the entry is not paid per token |
| One price or lifetime for a name several accounts serve | each account has its own; a reader combines them by providers.dev's R8 |
| A figure without its date and source | a price can be stale |
| A price for a model matched by rewriting its id | an entry is matched exactly or not at all |
| An entry worked out before a request is sent, where the routing leaves a choice | upstream decides the host and the model inside the executor, per request (6.1). Contract 2's `expected` is stated only where nothing is left to decide (5.2), and an answer still names its own |
| What an account last answered as, as what it will answer as | `answered` is a record with a day; the console and Pi say "last answered as" |

## 5. The contracts for tools

### 5.1 The plain account list: `include=accounts`

`GET /v1/models?include=accounts` is the owner patches' list, not Provimux's: each model gains `accounts`, the enabled accounts that serve it in the order they are tried, each with `provider`, `kind` (`oauth` or `apikey`), `priority` and, for an API key with a base URL, its `host`. It carries no marker, no `answered`, no `expected`, no `adds` and no value, and is no source of values: a tool that prices or limits by it guesses. Everything Provimux states about an account is contract 2's (5.2). `include=figures` is no longer served: an unknown value, ignored like any other.

| Request | The answer |
|---|---|
| `GET /v1/models` | upstream's, byte for byte |
| `?include=accounts` | the same list, and each model gains the plain `accounts` |
| `?include=entries` | contract 2 (5.2). `include=accounts,entries` is the same |

### 5.2 Contract 2: the entries, and no values

```
GET /v1/models?include=entries          (a client key, as for every /v1 request)
```

```json
{
  "object": "list",
  "contract": 2,
  "data": [
    { "id": "opus", "object": "model", "owned_by": "anthropic",
      "accounts": [
        { "provider": "claude", "kind": "oauth", "priority": 5, "account": "a.jvwtubr4vdp5dfnhj7jm",
          "answered": [ { "entry": "claude-subscription/claude-opus-5-5", "on": "2026-11-26" } ],
          "expected": "claude-subscription/claude-opus-5-5",
          "adds": { "cache.retention": "1h" } },
        { "provider": "devin", "kind": "oauth", "priority": 1, "account": "a.vymubsbmffkad6cmardq",
          "answered": [], "expected": null, "adds": {} }
      ] }
  ]
}
```

- **The rows** are those of `include=accounts` (5.1), in the order they are tried. Each row gains `account`, the account's marker (`X-Provimux-Account` on every answer it gives; `answered-by.md` 2.3), and with it `answered`, `expected` and `adds`; with `models.answered-by: false` no row has a marker, and none gains any of the four.
- **`answered`**: the entries this account's answers for this name to the caller's own key named, newest first, each with the day of the last answer that named it, and `null` for answers that named none (`answered-by.md`, "The record": per client key, at most four items, kept 90 days). Once an answer is written to its caller, the newest item on that caller's row of its account under the name asked for is that answer's entry, or `null`. An item is never an entry no answer of that account for that name carried. It is a record, not a promise: one item is what a tool may expect, as "last answered as", and takes the answer's own entry the moment there is one; several say the account's answers differ (a name on several models, a variant chosen by the caller's effort, a backend chosen by the client, a rule of the operator); empty says nothing is recorded yet.
- **`expected`**: the entry the gateway expects for this model on this account, where its routing leaves no doubt; `null` otherwise. It never names an entry other than the one the answer then names, and is `null` wherever the answer may name none. It is stated only where none of the decisions of `answered-by.md` 4.1 is left between the route and the wire:
  - the gateway names entries at all: Provimux's own main, `models.answered-by` on, no plugin for the credential or its provider;
  - no payload rule of the configuration can reach the body's `model`: a rule's path is read as the executor resolves it (a gjson path; `*` and `?` wildcards, a query, a modifier, the root and an escape count as "can"), whatever models the rule is limited to;
  - the account's configured headers set no `Host` and no credential header (`Authorization`, `Proxy-Authorization`, `x-api-key`, `api-key`, `x-goog-api-key`): a second signer or another host leaves the map no row;
  - the account sends over HTTP, not an upstream WebSocket (Codex, xAI with `websockets` on);
  - the name resolves to exactly one upstream model: no pool, no mapping Home forces. Reading the list moves no pool's rotation (`TestProvimuxListReadMovesNoPool`);
  - the request names a model: not a speech-only model (xAI's `grok-tts`, `grok-voice-tts-1.0`), a model whose output is audio, or an image model (Codex sends some to the paid API's host);
  - the host is fixed: the executor's default host or the account's base URL, `https` on the default port;
  - the executor sends that model to that host as it is: the Claude, Codex (not a login with the second sign-in), Gemini key, xAI key and OpenAI-compatible executors. Antigravity (a variant chosen per request), Devin (an effort variant), Vertex (a route chosen by the alias), Copilot (the route's id), Meta (a base URL it may mint), Kimi and AI Studio: `null`.

  The entry is then the map's (6.1) for that host, kind and signer, and the model as an answer's would be read. `TestProvimuxExpectedEntryIsWhatTheAnswerNames` sends every route of the executor matrix, and `TestProvimuxExpectedEntryReviewCases` a second signer, a wildcard payload rule on the model, a `Host` override and xAI speech; both fail where an expected entry differs from the one the answer names, or is stated where the answer names none.
- **`adds`**: what the gateway adds to an **ordinary conversation turn** on this account that selects a value providers.dev publishes, by the control it selects (the `id` of the entry's `request_controls` item); `{}` where it adds nothing; `null` where that is unknown, because a payload rule of the configuration can change a request's cache fields (below). A tool takes `null` as unknown, and refuses a paid action that depends on it. Today one: `"cache.retention": "1h"` exactly where the account takes Claude Code's fingerprint, Claude Code's disguise (cloaking) is on for it, it is not drawing on usage credits (below), and no payload rule can reach a cache marker (below); `{}` everywhere else. That is the executors' own decision: `adds` calls the Claude executor's `claudeAdds1hCacheTTL` on what its `resolveClaudeFingerprintPolicy` and its `claudeAccountCloaked` (the executor's cloaking decision, `resolveClaudeWirePolicy`'s `Cloak`, which both executor paths receive as `cloaked`) give for the credential its `claudeCreds` gives, linked by name (`go:linkname`, `sdk/cliproxy/provimux_claude_fingerprint.go`) because no layer commit may change the executors' package; nothing of it is copied: a Claude OAuth token (`sk-ant-oat…`, as a login or configured as a key), or a fingerprint profile of `claude-code-cli` on the account or on the `claude-api-key` entry its token matches (a login's token included). This holds on a Claude account for every request, and on a Kimi account for a request in Claude's Messages format (`/v1/messages`), which Kimi's executor sends through the Claude executor. `TestProvimuxAddsFollowTheExecutor`. On an ordinary turn where `adds` states the hour, the Claude executor gives each cache breakpoint that carries no ttl the 1-hour cache, streamed or not, and leaves a breakpoint that carries a ttl as it is. So the hour `adds` states is what the gateway adds to the breakpoints the client left without a ttl, not always what the body carries: a ttl the client wrote can change that (the known limitation below). With the default cloaking, a client's own `5m` on its first tool left both listings saying `1h` and the wire with no hour at all.

  **With cloaking off, no hour.** The hour is part of Claude Code's disguise. Where cloaking is off for the account (`cloak` mode `never` or `uncloak` on the account or on its `claude-api-key` entry, or `disable-claude-cloak-mode`), Provimux adds no hour to any request on it, whether or not the client placed its own breakpoints, and its `adds` is `{}`. With the default cloaking nothing changes. `TestProvimuxAddsWithoutCloaking` (cloaking `never` and `uncloak` against the default, with a bare client marker and with none, streamed and not, both listings and the wire), `TestClaudeExecutor_NoHourWithoutCloaking`.

  **Known limitation: a ttl the client wrote is not always sent as written.** Where the gateway places the breakpoints (any request but one from Claude Code itself or in explicit prompt-cache mode) and Claude Code's disguise applies, the disguise replaces the client's `cache_control` on the first user text block it marks with Claude Code's `{"type":"ephemeral"}`, and the client's system blocks lose the client's marker: where they are forwarded as system blocks or mid-conversation system messages, each gets Claude Code's `{"type":"ephemeral"}` instead; on the legacy reminder path (a model such as `claude-sonnet-4-6`, whose client system prompt goes into a `<system-reminder>` in the first user message) it carries no marker at all, so the client's system breakpoint is lost. The blocks with Claude Code's marker get the gateway's ttl (the hour within the plan, none on credits) whatever the client wrote; no more than 4 breakpoints are kept, the system and tool ones other than the last removed first; and, outside explicit prompt-cache mode, every 1h ttl after a breakpoint without the hour (in the order tools, system, messages) is removed, which on usage credits, where the gateway's own breakpoints carry no ttl, usually includes the client's 1h. Outside explicit prompt-cache mode, a probe, a title helper or a subagent without the 1-hour opt-in has every ttl removed; in explicit prompt-cache mode it keeps them (a title helper's 5m and 1h go out as written). Only in explicit prompt-cache mode does every ttl the client wrote go out exactly as written (the 4-breakpoint limit still applies). This is the behaviour before the usage-credits change too; a fix is listed for later.

  **On usage credits, `{}`.** Like Claude Code, the executor gives the hour only to an account that is not drawing on usage credits (overage), and on credits adds no hour anywhere. It learns that from Anthropic's answers (to messages, streamed or not, and to `count_tokens`), and only from an answer that says it outright: `Anthropic-Ratelimit-Unified-Status: rejected` with `Anthropic-Ratelimit-Unified-Overage-Status` `allowed` or `allowed_warning` is on credits; a unified status `allowed` or `allowed_warning` is within the plan. Every other answer leaves the state as it was: none of those headers, `rejected` with the overage status `rejected`, missing or unknown (Issue #5915's `org_spend_cap_reached` refusal), or an unknown unified status. Until such an answer the state is unknown and the hour is added, as before. While the latest such answer says credits, ordinary turns go out with breakpoints that carry no ttl (Anthropic's 5-minute default) and `adds` is `{}`; the next answer within the plan brings both back to the hour. It moves one answer late: the request whose answer first says credits went out with the hour. The `extended-cache-ttl-2025-04-11` beta is still sent.

  The state belongs to the account the upstream bearer bills to, keyed by a one-way fingerprint of the bearer (SHA-256 of the token the executor signs with; neither the token nor Anthropic's account id is kept): a login and a configured key that send the same token share it, and a replaced or refreshed token starts unknown, so its first request has the hour again. Only a route that signs with its own credential takes part: where the account's configuration sets a header that carries or replaces the credential (`Authorization`, `X-Api-Key`, `Proxy-Authorization`, `Api-Key`, `X-Goog-Api-Key`), the bearer on the wire is not the account's, so that route records no answer, follows no state and behaves exactly as before this change: the hour on ordinary turns, and `adds` `{"cache.retention":"1h"}` (an answer through it changes neither its own account's state nor that of the token the header carries). It is in memory and starts unknown at each start of the gateway. One account on credits leaves every other account on its own state. `TestProvimuxCreditsPerAccount` (the owner's acceptance case: `claude-fable-5-2` on two Claude logins, streamed and not; within the plan the hour; after an answer confirming credits the next turn has none; five refusals keep the last state both ways; an answer confirming the plan brings the hour back; the other login keeps its own state; before every request both listings for both logins against the upstream body; then the review's override: login A's route signing with B's token keeps the hour and changes neither state), `TestProvimuxCreditsByBearer` (a configured key with a login's token, `count_tokens`, a replaced token), `TestClaudeCreditsCredentialHeaderOverride`, `TestClaudeExecutor_CredentialHeaderOverrideKeepsTheHour`, `TestProvimuxAddsFollowTheExecutor`, `TestClaudeExecutor_NoOneHourCacheWhileOnCredits`, `TestClaudeCreditsStateFromHeaders`.

  **`null` where a payload rule can reach a cache field.** A payload rule runs last, on the finished body, and can write a lifetime the client never asked for or remove the one it did: an override of a Codex key's `prompt_cache_options.ttl` to `30m` sends 30 minutes where the client asked for 12 hours, so a tool that read `{}` would price a write the request does not get. With no such rule, `adds` never states an hour the gateway will not add (above, for what a client's own ttl does). The executor hands a payload rule's path to its JSON library as written, and that library's path parser is not exported, so `adds` reads the paths conservatively. After any leading colons (the library's key escape: `:system.1.cache_control.ttl` is `system.1.cache_control.ttl`), a path of a payload rule (`default`, `default-raw`, `override`, `override-raw`, `filter`, or `replace` by path) one of whose components, as a whole and in any case, is a cache field (`cache_control`, with its `ttl`; `prompt_cache_options`, with its `ttl`, `mode` and breakpoints; `prompt_cache_retention`; a `prompt_cache_breakpoint` marker), holds a wildcard (`*`, `?`), is empty, starts at the root or a modifier, holds a query, an escape, a quote, a pipe or another colon, or starts at `system`, `messages`, `tools` or `input` and ends at one of them as a whole, at an element of an array or at a `content`, can reach a cache field. Such a rule makes `adds` `null` on every account a request of which it can apply to (since 8.1.8-pmx.5; pmx.4 made it `null` on every account). Model names are not used: the gateway accepts and rewrites names in more ways than a list can enumerate in advance (aliases, pools, a thinking suffix after a space, an image model the executor picks, `auto`, a delegation to another executor), so the statement is the account's, the same on every model, and rests on the protocol alone. It is the account's own value only where (1) the account's kind (its serving executor's type) is one whose every path that applies payload rules was proven on the wire, with the protocols its executor passes there: the Claude executor's own accounts (a Claude login, an Anthropic key) `claude` (a turn, streamed or not, a token count); Codex (a login, a key, the WebSocket executor) `codex` (a turn, streamed or not, a WebSocket turn, a token count, a hosted image's turn), `openai-response` (a compaction) and `openai` (an image request); OpenAI-compatible keys `openai` (a turn, streamed or not, a token count, an image request) and `openai-response` (a compaction); Meta `meta`. Every other kind, a kind that can delegate to another kind's executor included (Kimi, Vertex), and a plugin's executor are `null` as soon as such a rule exists; and (2) every such rule has model entries, each naming a protocol none of the kind's protocols matches, compared by the executors' own selector (`payloadModelSelectorMatches` in `helps/payload_helpers.go`, linked by name, asked with the name `*`, so that only the protocol decides: case and surrounding space aside). An entry without a protocol, or a rule without an entry, reaches every account; the client's format (`from-protocol`), its headers and the entry's conditions on the body are read as matching. The statement is computed from the committed configuration. **The limit:** A statement is as fresh as the list it was read from: after a configuration change, read the list again. A reload commits the new configuration a moment before it replaces the executors, so for that instant a list can state the new configuration while a request still leaves under the old one. With the owner's rule (`muse-*`, protocol `meta`, `prompt_cache_retention: "24h"`) the Meta accounts are `null` on every model and the others state their own value; a rule limited only by a name is `null` everywhere, and is narrowed by giving it a protocol. A rule's own value is never stated. A rule on another plain key (`messages.0.content.0.text`, `temperature`, `reasoning.effort`) and a `replace` by role leave it, and so does one whose key only holds such a name (`metadata.throttle_group` holds `ttl` and is no cache field: its listings say `{}` and the wire carries the client's own lifetime). `TestProvimuxAddsWithPayloadRules` (Claude: the review's filter of the two ttls, plain and colon-prefixed, an override of a ttl, of a whole `cache_control` and of a whole message, a filter of `prompt_cache_options`: both listings `null`; `temperature` and `metadata.throttle_group`: the hour in both listings and on every breakpoint of the wire; streamed and not), `TestProvimuxAddsCodexWithPayloadRules` (a Codex key: no rule, `temperature` and `metadata.throttle_group`, `{}` and the client's `12h` on the wire beside the rule's value; an override of the ttl (`30m` on the wire) or of the mode, a filter of the options or of the retention, a default of a breakpoint marker: `null` in both listings), `TestProvimuxPathMayReachCacheFields`; and since pmx.5 `TestProvimuxAddsReachTheOwnersRule`, `TestProvimuxAddsReachANameIsNoLimit`, `TestProvimuxAddsReachByProtocol`, `TestProvimuxAddsReachUnrestricted`, `TestProvimuxAddsReachEveryRuleKind`, `TestProvimuxAddsReachFollowsAReload` (each row's statement in both listings, and its ordinary request compared on the wire with the same request under no rule: a stated value leaves the cache fields as they were, a `null` is a row the rule really changes or one listed as left by this request), `TestProvimuxAddsProtocolSetsOnTheWire` and `TestProvimuxAddsCodexWebSocketProtocol` (each request path's protocol: a rule on it changes the request, a rule on each other one leaves it), `TestProvimuxListedKindsApplyPayloadRulesOnlyWithTheirProtocols` (the executors' source read with its types: from each listed kind's executor methods, every function and method of the package it reaches, through calls, function and method values and interfaces; every call that applies payload rules must pass a protocol of the kind's set that the source tells, no expression may have another executor's type, and a call of a function value it cannot place must be one reviewed), `TestProvimuxProtocolComparisonIsTheExecutors`, `TestProvimuxAddsReachReviewFindings` (the review's findings 1 to 6), `TestProvimuxAddsReachAfterAReload` (a rule that goes away and one that arrives, once the reload has completed) and `TestProvimuxAddsListDuringAFirstRequest` (lists read during an account's first request, clean under `-race`).

  It is **not** added to these requests, each of which a client can tell from its own request:
  - **a probe**: `max_tokens` 1, no tools, and one user message whose whole text is `quota`, `test`, `.`, `probe`, or `Hi` with a `cache_control`;
  - **a title helper**: a system prompt or message holding "Return a short title", "naming a coding session" or "Write the title in the predominant language", or an output schema whose only property is `title`;
  - **a subagent without the 1-hour opt-in**: the header `X-Claude-Code-Agent-Id` or `X-Claude-Code-Parent-Agent-Id`, a `parent_session_id` in `metadata.user_id`, or `cc_is_subagent=true` in the system prompt; with a `"ttl":"1h"` in its body or the beta `extended-cache-ttl-2025-04-11` it gets the hour;
  - **explicit prompt-cache mode**: `prompt_cache_options.mode` `explicit`.

  One case a client **cannot** tell from its request: a client the gateway confirms as Claude Code itself places its own breakpoints and gets nothing added (the gateway decides this from the request's fingerprint). `TestProvimuxAddsOnTheWire` sends an ordinary turn, a probe, a title helper and a subagent, streamed and not, on an account that states the hour and on one that states nothing, and fails where the wire disagrees with `adds`.
- **`contract`: 2.** No price, no lifetime, no limit.

**How a tool uses it.** For a model, take the entries the first account's answers named, else its `expected`, and read them from providers.dev (R2; several accounts or entries: R8). `adds` gives the lifetime a request asks for before the first answer (R5); `null` leaves it unknown. Per answer, `X-Provimux-Entry` (on the Responses WebSocket the field `provimux_entry` of the turn's `response.created`) names the answer's entry, and `X-Provimux-Account` is the `account` of the row that answered. An answer with no entry, or no statement at all, has no values: a tool guesses in neither (`answered-by.md` section 4). After an answer, its `X-Provimux-Entry` names the entry, and the answer's own write split the lifetime. A tool never works out an entry from a model's name, owner or host.

**What we promise for contract 2.** The keys above, their types and meanings; `expected` is `null`, never a guess, wherever the routing leaves a choice; `adds` names only what the gateway itself adds, and is `null`, never `{}`, where a payload rule can change it; no value of providers.dev is ever passed. Keys and enum values may be added: a tool ignores what it does not know and treats an unknown enum value as unknown. A change that breaks any of this is served under a new include value, with contract 2 still answered for at least two Provimux releases that say so in their notes.

**What we do not promise.** That an answer has an entry. That the next answer of an account is the entry its row shows. That the account listed first is the one that answers. With `models.answered-by: false` there is no statement on an answer and no marker on a row.

`GET /v8/management/provimux/model-routes` gives the same `expected` and `adds` (`{}` where nothing is added) on each route that carries an `account`, and its route and model `limits` and route `reasoning` are the named entries' (4.0), null where none is named.

## 6. Holding the summaries

### 6.1 Which entry an answer is

An entry is a fact of one answer, never of an account.

`entry` is `<providers.dev provider>/<model id>`, providers.dev's own form of a reference (the provider never contains a slash).

- **It is worked out in one place, when an answer is stated** (`answered-by.md`, "Where an entry is named"), from the request the gateway sent for that answer. Two facts are read from that request as the transport was handed it (`answered-by.md` 4.2): the **host it was sent to** and the **model id in it**. Two are the credential's: the gateway's provider of it (which executor sent) and its kind. The account's configured base URL, the registry, the model the usage reporter was told and anything providers.dev sent are not read.
- The provider comes from the map below. A host matches when the request went to exactly that host over `https` on the default port.
- The model is the id in the request, unchanged, with three exceptions that name the same model: OpenRouter's routing suffix (`:nitro`, `:floor`) is taken off; a Devin request id (an effort variant, with or without `devin/`) is the entry its row of providers.dev's Devin listing names, by the row's `id`, `aliases` or `variants` (row 3 of the reading rules, R3), never Devin's catalog: none where the row names no entry, where no row has the id, or where no listing is held (`modellists.EntryModel`; `TestProvimuxDevinEntryByContract`); on Vertex's native route the id is the one in the URL, without Google's publisher. Vertex's OpenAPI route sends `<publisher>/<model>`, and that is the id.
- Exact or nothing: no dots for dashes, no dates removed.
- It says where the model would be, not that an entry exists.
- Where any of the facts is missing there is no entry. There are three such kinds, below the table.

| The request was sent by | to the host | with | providers.dev provider |
|---|---|---|---|
| the Claude executor | `api.anthropic.com` | a login's token: the request carries `Authorization` and no `x-api-key` | `claude-subscription` |
| the Claude executor | `api.anthropic.com` | a key: the request carries `x-api-key` | `anthropic` |
| the Codex executor | `chatgpt.com` | a login | `openai-codex` |
| the Codex executor | `api.openai.com` | a key | `openai` |
| the Copilot executor | `api.githubcopilot.com` or another `*.githubcopilot.com` host the login was given | a login | `github-copilot` |
| the Antigravity executor | `cloudcode-pa.googleapis.com`, `daily-cloudcode-pa.googleapis.com`, `daily-cloudcode-pa.sandbox.googleapis.com` | a login | `antigravity`; the variant that was sent (`…-high`) is the model |
| the Devin executor | `server.codeium.com` | a login | `devin` |
| the Meta executor | `api.meta.ai` | a login | `meta-subscription` |
| the xAI executor | `api.x.ai` | a key that nothing on the account marks as not the paid API (no `using_api` other than true in its attributes or metadata) | `xai` |
| the Gemini executor | `generativelanguage.googleapis.com` | a key | `google` |
| the Vertex executor | a host the executor treats as Google's (`helps.IsGoogleVertexHost`: `aiplatform.googleapis.com`, `<region>-aiplatform…`, `<region>.aiplatform…`, `aiplatform.<us\|eu>.rep.googleapis.com`) | a service account or a key | `google-vertex` |
| any executor | `openrouter.ai` | a key | `openrouter` |
| any executor | `api.deepseek.com`, `api.moonshot.ai`, `api.mistral.ai`, `api.groq.com`, `api.cerebras.ai`, `api.fireworks.ai`, `api.together.ai`, `api.together.xyz` (the exact host, no subdomain) | a key | `deepseek`, `moonshotai`, `mistral`, `groq`, `cerebras`, `fireworks-ai`, `togetherai` |

Rows the table does not have, on purpose, each **none**:

| Sent | Why none |
|---|---|
| A Codex login's request to `api.openai.com` (the second sign-in, for a client that is not Codex's own) | neither the ChatGPT backend providers.dev measures as `openai-codex` nor the paid API: a subscription's token on the API's host ; the host says it |
| A Codex key's request to `chatgpt.com` (a key without a base URL) | not the paid API |
| An xAI request to `cli-chat-proxy.grok.com`, or to any host but `api.x.ai`; any xAI login | providers.dev's `xai` is the paid API |
| A Meta key | on `api.meta.ai` it is either the paid API or the key a Muse Code subscription applies to; neither the request nor the account says which |
| A Kimi login | its host decides between two plans, and the model lists' row for it is an inference |
| AI Studio, a Gemini login, the Gemini CLI login, a Gemini Interactions key on Google's host | not the paid API, or not measured as an entry |
| A login's request to any host but its own backend's; any request to a host this table does not name | not known, and never guessed from the model's name |

**The three kinds of no entry.** An answer names no entry when:

1. **The map has no row** for what was sent: the tables above.
2. **The gateway could not be certain what it sent** (`answered-by.md`, "Where an entry is named"): the request left over an upstream WebSocket (Codex or xAI with `websockets` on) or through AI Studio's browser; its body is in a form the reader does not know (a multipart upload, an encoding other than zstd); it carried no model, or one in its URL and another in its body; or more than one request of the attempt could have produced the answer.
3. **A plugin took part**: a plugin made or changed the credential (a plugin can set an account's provider and kind to anything), or a plugin's executor was put in place for the provider since the gateway started.

A model a plugin lists is no longer a kind of its own. Where a plugin's executor answers, the answer names nobody at all (`answered-by.md` 5.3). Where the account's own executor sends the model to the account's own host with a credential the gateway made, the request is what it is, whoever put the name on the list.

A second sign-in, a thinking group and a pool need no rule of their own: the table decides by the host, the variant sent and the model sent.

### 6.2 The request

`GET /api/v1/entries` returns entry summaries, filtered by `provider`, at most 200 a page. **The site's API needs no addition.**

```
GET https://providers.dev/api/v1/entries?provider=<the fixed set>&limit=200&offset=<0, 200, …>
User-Agent: provimux/<version>
If-None-Match: <the page's ETag, when one is held>
```

- **The fixed set** is every provider the map of 6.1 can name (`modellists.EntryProviders`; `TestEntryProvidersAreTheMapsRows` keeps the two in step): `anthropic`, `antigravity`, `cerebras`, `claude-subscription`, `deepseek`, `devin`, `fireworks-ai`, `github-copilot`, `google`, `google-vertex`, `groq`, `meta-subscription`, `mistral`, `moonshotai`, `openai`, `openai-codex`, `openrouter`, `togetherai`, `xai`. The listings' request asks for the same set and, as on pmx.3, the login types' listings that shape requests (`kimi-code-plan-global` among them; `model-lists.md` 13.6). It does not depend on the accounts a user has, so the request is the same for every user and tells the server nothing about him (the rule of `model-lists.md` section 7). An answer can name no entry of a provider outside it.
- **Size** (dataset of 2026-12-01): 701 entries in four pages, 1.8, 1.4, 1.2 and 0.7 MB decoded; with `If-None-Match` a `304` with no body. The disk copy holds every summary as received, about 5 MB; it is bounded at ten pages of 8 MB.
- **When:** in the round that fetches the listings (`sdk/cliproxy/provimux_published_lists.go:37-44`): at start in the background, every 6 hours, on `POST /v8/management/models/refresh`; after a failure 10 minutes, then 1 hour, each counted from the start of the failed fetch. Pages one after another until `next_offset` is null, at most 10. A redirect is followed only to the same host over `https`.
- **A fetched document replaces the held one only if** every page is a `200` or a `304`, well-formed, at most 8 MB, all pages name one `dataset_version`, together they hold `total` entries, at least one of them can be read, and `generated_at` is not before the held document's and not more than 24 hours ahead of the gateway's clock. Anything else is a failed fetch: the held document stays, and the failure is recorded as a code. An entry Provimux cannot read is left out alone, and so is a value only a broken summary carries.
- **Disk:** `model-lists/figures.json` beside `published.json`: the summaries as received (schema 2), the dataset version, the dates and each page's `ETag`. pmx.3's copy (schema 1, contract 1's records) is of another schema and is ignored like any other (below). Mode `0600`, temporary file and rename (`internal/provimux/modellists/published.go:387`). A file that does not parse, is of another schema, whose pages and entries disagree, or that was generated more than 24 hours ahead of the gateway's clock is ignored with one warning and replaced by the next accepted document. The file is the gateway's own: its entries are not read again one by one. Leftovers of an interrupted write are removed when the copy is read.
- **Never blocking:** no request is awaited at start or on any path that serves a client. The disk copy is read at the start of the first round with the switch on, before any request of that round, the listings' included; a start without network gives the summaries of the last run, with their dates.
- **Unreachable:** the held document stays, however old; its dates say so. With nothing held, no reader has a summary: every value read from them is unknown.
- **The switch:** `models.published-lists: false` already means "Provimux never contacts providers.dev" (`internal/registry/catalog_config.go:21-24`). It turns this request off too: nothing is held or read from it, the disk copy is not read. A fetch under way when it is turned off asks its remaining pages and is not applied. Off in a test binary and in Home mode, as the listings are.
- **Through the configured proxy,** within 30 seconds a page.

No model list, no route and no request to a vendor depends on any of it. No executor, translator or auth file changes.

### 6.3 What the operator sees

`GET /v8/management/provimux/model-routes` gives `answered` on each route that carries an `account` (`internal/api/handlers/management/provimux_model_routes.go`): the same record as contract 2's, every client key's together, with the time of each item where the list gives the day (`pui13/openapi.yaml`, `RouteAnswered`), and `expected` and `adds` as in 5.2. No route carries a predicted entry.

Log: `prices and cache lifetimes from providers.dev: dataset 89105175… of 2026-11-25, 584 entries`, and on a failed fetch `prices and cache lifetimes from providers.dev: fetch failed (<code>); keeping dataset …` (or `no figures are held`).

## 7. Known limits

- A disk copy edited by hand so that it still parses shows its values until the next accepted fetch (six hours at most).
- The six hours and the back-off are counted from the start of the summaries' fetch, so they move by the seconds the listings' request of the same round takes.
- A fetch under way when the switch is turned off asks its remaining pages (at most ten) and is not applied.
- A gateway whose clock is more than 24 hours behind holds no summaries: every dataset is dated ahead of it.
- The limits of the entry and of `answered` are those of `answered-by.md`.
