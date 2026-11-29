# Logins in Provimux

Reference for subscription logins (`oauth`). Provimux's [README](../README.md) covers API keys; this page covers what
Provimux does only for logins.

Provimux can also use a subscription login you own; whether a provider allows that is set by its terms, and you are
responsible for following them.

- A login is added with CLIProxyAPI's own sign-in, or with **Add account** in
  [the console](../README.md#the-console-provimux-ui), and serves its models beside your keys, by priority.
- In Pi, [pi-provimux](https://github.com/ngvoicu/pi-provimux) shows a login as `sub` where a key shows as `api`
  (`Anthropic sub, fallback api`), and pi-cache-keeper warns when an API key answered for a model you reach through a
  login.

## Live model lists for each login

**What you get.** Each Claude, Codex, Meta and Devin login, and each Gemini API key, registers the models
its own account lists, not only the shared catalog. Copilot and Antigravity logins, whose lists CLIProxyAPI already
reads, also offer the models the catalog doesn't have yet. Models the provider has retired, or doesn't offer to your
account, disappear from the list, and new models appear on the day the provider lists them.

The shared catalog is router-for-me's, and it stays Provimux's base list: a login's own live list decides which
models it offers, the catalog gives the values of every model it has, and a login without a live list (Kimi and xAI
for now, API keys, or before the first fetch) offers the catalog.

**Why it matters.** The shared catalog is edited by hand. It can list a model a day late, keep a retired model that
then answers 404, or list a model your plan is refused.

![A diagram titled "models.live-lists: each login registers what its own account lists", with two columns, "The shared catalog" and "What the login serves". Claude login: the catalog has claude-opus-5-5, claude-sonnet-5-5, claude-haiku-5-5, claude-opus-4-1-20250805 and claude-3-7-sonnet-20250219; the login serves the first three, and the two older models are struck through. Codex login: the catalog has gpt-6.1-terra and gpt-6-chat-thinking; the login serves gpt-6.1-terra, gpt-6-chat-thinking is struck through, and gpt-6.2-sol is added in green. The legend reads: in both: the catalog's values; not in the login's list: hidden; not in the catalog yet: added from the provider.](media/live-lists.png)

**How to turn it off.** It is on by default.

```yaml
models:
  live-lists: false
```

- Provimux fetches each login's list in the background: at startup, every 3 hours, on
  `POST /v8/management/models/refresh`, and when a login is added or replaced. Requests never wait for it.
- A login registers exactly the models its list names, plus the image, video and speech models CLIProxyAPI adds
  itself. For a model the catalog has, the catalog's values stay, as before: window, output limit, reasoning levels,
  input types. The provider's description only fills a field the catalog leaves empty (never the reasoning settings),
  and a value no source states stays unknown. Models the catalog doesn't have yet are added from the provider's own
  description: Claude gives the context window, output limit, reasoning levels and image input; Codex the context
  window, reasoning levels and input types; Devin the context window, output limit, image input and, through its
  variant ids, the reasoning levels; Gemini keys the input and output limits. Meta lists only model ids. Hidden Codex
  entries are never added.
- Kimi and xAI logins are not asked yet: they keep the catalog exactly as before. Their lists will be asked once one
  real answer from each has been recorded and checked against the ids their requests use.
- A fetch replaces a list only when it is complete (every page) and names at least one model, within 30 seconds; a
  provider that does not answer in time counts as a failed fetch.
  Until a list arrives, or while fetches fail (retried every 10 minutes), the catalog or the last good list is used:
  a provider outage never empties a login. A list belongs to the login's account, so a login file replaced by another
  account never keeps the old list.
- Lists are kept on disk, in `model-lists/` beside the console's `static/` folder (mode 0600: model ids and values,
  the fetch time and a hash of the account, no token, email or file name), so a start without network serves the
  lists of the last run. A list that could not be refreshed for 7 days (by its own fetch time) gives way to the
  catalog, with one log line. Files are never deleted, also those of removed logins: each is small, one per account,
  two logins of one account share it, and a file of another account or login type is ignored when read.
- API keys without their own models list keep the catalog, except a Gemini key on Google's own host. API keys with
  one refresh it as [Model lists for API keys](../README.md#model-lists-for-api-keys) says. Changing `live-lists` in a running instance applies at once.

## Devin: real output limits, and a quota pause per model

**Real output limits.** CLIProxyAPI lists every Devin model with a 64,000-token output limit and enforces it.
Provimux's Devin list carries each model's own limit, read from Devin's model configuration. For example:
`claude-opus-5-5` and `swe-2` 128,000, `kimi-k2-6` 8,192, `kimi-k2-7` 16,000, `kimi-k3` 131,072,
`deepseek-v4-1-flash-1017` 384,000, `gemini-4-argon` 1,000,000. A model with several variants takes the smallest of
them.

The list ships inside the binary. By default Provimux, like CLIProxyAPI, replaces it with CLIProxyAPI's published
list, which still says 64,000. To use the real limits, start with `--local-model`, or generate a list and point the
config at it:

```bash
go run ./cmd/fetch_devin_models --output /path/to/devin_models.json
```

```yaml
models:
  devin-catalog: "/path/to/devin_models.json"
```

**A quota pause per model.** When a Devin login runs out of its daily or weekly quota, CLIProxyAPI pauses the whole
login until the quota resets, including the models Devin keeps serving without a quota (`swe-2`, `swe-2-flash`). With
this option the pause stays on the model that was refused, the same option the Codex and Claude providers have:

```yaml
oauth:
  providers:
    devin:
      model-level-cooling: true
```

It is off by default. One known limit: with the option on, Provimux may not learn the quota's reset time, so a metered
model retries with a growing backoff (1 second up to 30 minutes, one quick refused request each time) instead of
waiting for the reset.

## Conversations kept across a restart

[Conversations keep their account across a restart](../README.md#conversations-keep-their-account-across-a-restart)
for the logins that hold their provider's own id for the account. A Claude login whose file does not hold its ids
yet gets them at its first request, and CLIProxyAPI saves them to the login file: its conversations are kept from
the next start.
