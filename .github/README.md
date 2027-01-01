<h1>
  <a href="https://providers.dev"><picture>
    <source media="(prefers-color-scheme: dark)" srcset="provimux/media/brand/lockup-dark.svg">
    <img alt="Provimux by providers.dev" src="provimux/media/brand/lockup-light.svg" width="224" height="56">
  </picture></a>
</h1>

<p>
  <a href="https://github.com/ngvoicu/provimux/releases/latest"><img alt="Latest release" src="https://img.shields.io/github/v/release/ngvoicu/provimux?label=release&amp;color=4338ca"></a>
  <a href="../LICENSE"><img alt="License: MIT" src="https://img.shields.io/github/license/ngvoicu/provimux?color=4338ca"></a>
  <a href="https://github.com/router-for-me/CLIProxyAPI"><img alt="Built on CLIProxyAPI" src="https://img.shields.io/badge/built%20on-CLIProxyAPI-4338ca"></a>
</p>

**One key for every AI account.**

One self-hosted, OpenAI-compatible endpoint for your AI API keys, with fallbacks, prompt caching, and cost estimates by
model and client key.

**Provimux**, by [providers.dev](https://providers.dev), is a self-hosted AI gateway for you or your whole team. Put
your Anthropic, OpenAI, Gemini, Vertex, xAI and Meta keys, OpenRouter and any OpenAI-compatible service behind one
endpoint that speaks the OpenAI, Claude and Gemini formats, give each person their own client key, and point their
tools at it. Several keys can serve one name, tried by priority, so a rate-limited key hands the request to the next.
To keep the prompt cache in use, Provimux adds cache markers on OpenRouter, keeps each conversation on one upstream,
and forwards the longer cache lifetime on OpenAI API keys. Provimux identifies the answering account and, when it can map the
upstream request, the model it sent; the console's Savings page estimates cost by model and client key. Provimux is an
open-source (MIT) distribution of [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) by router-for-me,
tested against each CLIProxyAPI release.

**Provimux** · the endpoint (this repository) &nbsp;·&nbsp; **[provimux-ui](https://github.com/ngvoicu/provimux-ui)** · its
web console &nbsp;·&nbsp; **[providers.dev](https://providers.dev)** &nbsp;·&nbsp; **[Working-day benchmark](https://providers.dev/benchmarks/working-day/)**

```bash
brew install ngvoicu/tap/provimux
```

Before the first start, open `$(brew --prefix)/etc/provimux.conf` and set two things: `management.secret-key`, a
secret you choose for the console, and at least one client key of your own under `access.api-keys` (the file ships
with none, and while the list is empty every request is refused). Then start the service and check that the gateway
accepts your client key:

```bash
brew services start provimux
curl -fsS http://127.0.0.1:8317/v1/models -H "Authorization: Bearer <your client key>"
```

The console is at `http://127.0.0.1:8317/management.html`; sign in with your management key. By default it signs in
only on the server itself: from another machine the page opens but the sign-in is refused, until you set
`management.allow-remote: true` ([For a team](#for-a-team)). Step by step, Docker, release archives and building
from source: [Install](#install).

## What Provimux adds

**What you get with your API keys.**

1. **One address for every tool.** Put Anthropic, OpenAI, Gemini, Vertex, xAI, Meta, OpenRouter and any
   OpenAI-compatible key behind one endpoint speaking OpenAI, Claude and Gemini formats. Set a virtual model (`opus`)
   and change what is behind it without touching your tools.
2. **No stalled work when a provider has a bad minute.** Put several keys behind one virtual model (`opus`: your
   Anthropic key first, then OpenRouter). A rate-limited or cooling-down key hands the request to the next; an
   overloaded Anthropic or OpenAI key [gets one quick second try first](#an-overloaded-provider-does-not-cost-you-your-first-account);
   once the first key is free, a conversation can
   [go back to it by itself](#a-conversation-that-fell-back-goes-back-by-itself) after a wait you set.
3. **Reuse a cached prompt while the provider keeps it.** Keep each conversation on the same key,
   [even across a restart or upgrade](#conversations-keep-their-account-across-a-restart) (when session affinity is
   on). Also includes [cache markers and a stable session on OpenRouter](#openrouter-built-in) and passing through the
   [longer cache lifetime your client asks of OpenAI](#the-longer-prompt-cache-on-openai-api-keys) (for example 12
   hours).
4. **Know what answered, with cost estimates by model and client key.** Provimux identifies
   [the answering account](#which-account-answered) and, when it can map the upstream request,
   [the model it sent](#which-model-entry-answered); your tools can then get
   [that model's published prices and cache lifetimes](#prices-and-cache-lifetimes-for-your-tools) from
   providers.dev; [Savings](#savings-cost-estimates-by-model-and-client-key-and-what-prompt-caching-was-worth) gives cost estimates by
   provider, host, model and client key (a model without a price is counted but left out of the amounts), with
   OpenRouter's own reported cost where it gives one, and what prompt caching was worth.
5. **New models without editing the config, and only the ones you want.** OpenRouter and other OpenAI-compatible
   entries can [discover new models on refresh](#model-lists-for-api-keys). Claude, OpenAI, xAI, Meta and Gemini keys
   with configured model rows can do this too. Vertex and Interactions keys are excluded. One switch,
   [Serve only virtual models](#serve-only-virtual-models), serves only your virtual models.
6. **For a team.** [One client key per person](#for-a-team), removed without touching the others; usage and cost
   estimates per client key on Savings; [a web console](#the-console-provimux-ui) to add, fix and turn off keys; and
   [Pi](#works-with-pi) support.

**Cache: reuse a cached prompt while the provider keeps it.**

- **[OpenRouter built in](#openrouter-built-in).** Cache markers added where the client sent none (Claude among
  them), a 1-hour lifetime kept through translation, one upstream per conversation so the cache keeps being read, and
  each model's real limits and reasoning levels for an OpenRouter key.
- **[The longer prompt cache on OpenAI API keys](#the-longer-prompt-cache-on-openai-api-keys)**: a client's
  `prompt_cache_options.ttl` (for example `"12h"`) is forwarded instead of removed.
- **[Conversations keep their account across a restart](#conversations-keep-their-account-across-a-restart).** After
  an upgrade or restart, a conversation goes back to the key whose cache holds it — when session affinity is on and the
  client sends a session id.
- **[An overloaded provider does not cost you your first account](#an-overloaded-provider-does-not-cost-you-your-first-account).**
  Provimux tries the same key once more before moving down your list when Anthropic's or OpenAI's own API refuses a
  request as overloaded.
- **[Send a conversation back to your first account](#send-a-conversation-back-to-your-first-account).** A client can
  check which key its conversation is bound to, see whether a higher-priority key is free again, and release it so the
  next message uses the first free key (requires session affinity on).
- **[A conversation that fell back goes back by itself](#a-conversation-that-fell-back-goes-back-by-itself).** A
  conversation that fell back to a lower-priority key returns on its next message after a quiet period with no message
  routed to an account. Off by default; enable with `routing.session-affinity-return.cold-after`.
- **[A Codex WebSocket replay that stays a replay](#codex-websocket-a-full-replay-stays-a-replay)**: a re-sent
  conversation is no longer merged into a double transcript billed at about twice the input.

**Clarity: you see which key serves which models, which account answered, and cost estimates by model and client key.**

- **[Which account serves each model, and which one answered](#which-account-serves-each-model-and-which-one-answered).**
  The model list names, per model, the API keys (`apikey`) and any logins (`oauth`) behind it, by priority, and every
  response says which one answered.
- **[Which model entry answered](#which-model-entry-answered).** An answer names the providers.dev entry of the
  model the key received when Provimux can map the request it sent, so a tool can know the price and the cache
  lifetime of what really answered.
- **[Prices and cache lifetimes for your tools](#prices-and-cache-lifetimes-for-your-tools).**
  `GET /v1/models` with header `X-Provimux-Protocol: 3` returns `gateway_protocol: 3` and, per model and account under
  `accounts[].forecast`, the providers.dev entries your answers were and the one Provimux expects, so a tool reads
  prices and cache lifetimes from providers.dev itself; a client that does not send the header gets the list as before.
- **[Savings](#savings-cost-estimates-by-model-and-client-key-and-what-prompt-caching-was-worth)**: daily usage totals kept across
  restarts, valued at the list price providers.dev publishes for the entry each answer named: cost estimates by provider, host, model and client key (and the cost
  OpenRouter reported), and what prompt caching was worth.
- **[Model lists for API keys that keep themselves up to date](#model-lists-for-api-keys).** A key with its own
  models (every OpenAI-compatible entry, such as OpenRouter) also offers the models its service lists, without a
  save in the console; `excluded-models` and `fixed-models` keep it to what you want.
- **[Serve only virtual models](#serve-only-virtual-models).** One switch, off by default: only your virtual models
  (the names your config sets, and the models you keep) are listed and served; every other model is treated as
  excluded, and a tool that asks for one is told why.
- **[The right context and output limits](#the-right-context-and-output-limits-for-configured-models)** for the
  models you declare under an API key.
- **[Its own console pages](#the-console-provimux-ui)** in provimux-ui: **Accounts**, **Models** (every name you can
  send and the keys behind it, by priority, with the cooldown recorded and its reason), **Savings**, and **Restarts**
  (what a stop or an upgrade does to answers in flight and conversations under way, and the two settings for it), read
  from [Provimux's own endpoints](#model-routes-and-live-list-status-for-the-console).
- **[Works with Pi](#works-with-pi)**, through two extensions that show which key answered.


![A diagram headed "Your API keys behind one self-hosted endpoint, a client key per person. For a team, credentials billed to the company; a subscription login only as its provider's terms allow." On the left, "Your tools, and your team's": Pi, Codex CLI, Claude Code, and any OpenAI-, Claude- or Gemini-format client. They point at the middle box, Provimux at http://&lt;your-server&gt;:8317, which lists: which account serves each model, and which one answered; each login's own model list; OpenRouter caching, sessions and limits; the right context and output limits. Provimux points at "Your accounts" on the right: Claude subscription (oauth), Claude API key (apikey), Codex subscription (oauth), and OpenRouter key (apikey, openrouter.ai).](provimux/media/overview.png)

Then: [Install](#install) · [For a team](#for-a-team) · [The console](#the-console-provimux-ui) ·
[Versions and releases](#versions-and-releases) · [Features in detail](#features-in-detail) ·
[Subscription logins](#subscription-logins) · [Requests to providers](#requests-to-providers) ·
[Support](#support) · [Built on CLIProxyAPI](#built-on-cliproxyapi) · [License](#license)

## Install

By default Provimux reads its settings from `config.yaml`, keeps its logins in the auth folder `~/.cli-proxy-api`, and
listens on port 8317.

### Homebrew

macOS (Apple silicon and Intel) and Linux (x64 and Arm), from the tap [ngvoicu/homebrew-tap](https://github.com/ngvoicu/homebrew-tap):

```bash
brew install ngvoicu/tap/provimux
```

The formula needs Homebrew 6.0.12 or newer; an older one stops with that message before installing anything (`brew
update` brings it up to date).

The config is `$(brew --prefix)/etc/provimux.conf`, created from `config.example.yaml` on first install, readable by
you alone, and never overwritten. Before the first start, set two things in it:

1. **The management key**, `management.secret-key`: a secret you choose. You sign in to the console with it; while it
   is empty, the management API is off and the console cannot sign in.
2. **At least one client key**, under `access.api-keys`: the key your tools send. The file ships with none, and while
   the list is empty every request to the API is refused (401). `openssl rand -hex 24` makes one. A config from an
   earlier install may still hold the template's three placeholder keys, `your-api-key-1` to `your-api-key-3`:
   replace all three, because a single one left keeps the API off ("Example API key detected" in the console).

```yaml
management:
  secret-key: "a-secret-you-choose"
access:
  api-keys:
    - "a-long-random-key-of-your-own"
```

Start the service and check that the gateway accepts your client key:

```bash
brew services start provimux
curl -fsS http://127.0.0.1:8317/v1/models -H "Authorization: Bearer a-long-random-key-of-your-own"
```

`{"data":[],"object":"list"}` means it does: the list fills once you add a provider key ([Your
accounts](#your-accounts)). `curl` printing an error 401 means the key is not in `access.api-keys`, 403 that a
placeholder key is still there. Then open the console on the same machine, `http://127.0.0.1:8317/management.html`,
and sign in with your management key.

**The console is local by default.** Until `management.allow-remote` is `true`, the management API answers only
requests from the server itself: from another machine, `http://<your-server>:8317/management.html` opens, but the
sign-in is refused ("remote management disabled"). To manage the server from elsewhere, set
`management.allow-remote: true` in the config (it applies when the file is saved) and sign in with the same
management key, over HTTPS outside a network you trust ([For a team](#for-a-team)).

**The config is yours alone.** It holds your provider keys, your client keys and the management key. Homebrew
creates it readable by its owner only (mode 0600), and Provimux keeps it so: at every start and every save it sets
the file back to 0600, with a line in the log when it changed it (and an error that says how to fix it when it
cannot), creates a new auth folder at 0700, and sets the login and state files it writes there to 0600; other files
in that folder keep their modes. A config from an earlier install was readable by every user of the machine (0644) until Provimux next
starts. Check and fix yours now with one command; the line it prints starts with `-rw-------`:

```bash
chmod 600 "$(brew --prefix)/etc/provimux.conf" && ls -l "$(brew --prefix)/etc/provimux.conf"
```

If other people have accounts on that machine, consider replacing the keys the file held. With Docker or a release
archive, the same command on your `config.yaml` (`chmod 600 config.yaml`) does it.

### Docker

linux/amd64 and linux/arm64, `ghcr.io/ngvoicu/provimux`. The image holds only the template,
`/CLIProxyAPI/config.example.yaml`; it needs a `config.yaml` from you, so make one first, in a folder of its own:

```bash
mkdir provimux && cd provimux
docker run --rm --entrypoint cat ghcr.io/ngvoicu/provimux:latest /CLIProxyAPI/config.example.yaml > config.yaml
chmod 600 config.yaml
mkdir auths
```

In `config.yaml`, set the management key (`management.secret-key`) and at least one client key of your own under
`access.api-keys`, as for [Homebrew](#homebrew). Then start it and check that it accepts your client key:

```bash
docker run -d --name provimux -p 127.0.0.1:8317:8317 \
  -v "$PWD/config.yaml:/CLIProxyAPI/config.yaml" \
  -v "$PWD/auths:/root/.cli-proxy-api" \
  ghcr.io/ngvoicu/provimux:latest
curl -fsS http://127.0.0.1:8317/v1/models -H "Authorization: Bearer <your client key>"
```

Create `config.yaml` before the first `docker run`: when the file is missing, Docker mounts an empty folder in its
place and Provimux stops at start. `-p 127.0.0.1:8317:8317` publishes the port to this machine only; for other
machines, use `-p 8317:8317`.

**The console in a container.** Requests from the host reach the container through Docker's network, so Provimux
counts them as remote: until `management.allow-remote: true`, the console's sign-in is refused ("remote management
disabled"), in the host's own browser too. Set it in `config.yaml` to use the console, with a long management key.

The image is built as CLIProxyAPI's is and uses its paths: the config at `/CLIProxyAPI/config.yaml`, the auth folder
at `/root/.cli-proxy-api`, logs in `/CLIProxyAPI/logs` and plugins in `/CLIProxyAPI/plugins`. Each release is also
tagged with its version (`ghcr.io/ngvoicu/provimux:8.1.8-pmx.2`).

**Compose.** The repository's `docker-compose.yml` runs the same image (`ghcr.io/ngvoicu/provimux:latest`, or
`CLI_PROXY_IMAGE` when set) with the same mounts, so make `config.yaml` and `auths` as above, beside it, then run
`docker compose up -d`. It also publishes the callback ports of the subscription logins, and gives a stop 40
seconds (`stop_grace_period`). `docker compose build` builds the image from this repository
(`.github/provimux/Dockerfile`).

The image's default `TZ` is upstream's `Asia/Shanghai`, and [Savings](#savings-cost-estimates-by-model-and-client-key-and-what-prompt-caching-was-worth)
keeps its totals per day of that zone: set `TZ` (e.g. `-e TZ=Europe/Bucharest`) before the first run, since days
cannot be re-cut later.

### Release archives

Download the archive for your system from [Releases](https://github.com/ngvoicu/provimux/releases):

| System | Archive | Binary |
|---|---|---|
| macOS, Apple silicon | `provimux_<version>_darwin_aarch64.tar.gz` | `provimux` |
| macOS, Intel | `provimux_<version>_darwin_amd64.tar.gz` | `provimux` |
| Windows, x64 | `provimux_<version>_windows_amd64.zip` | `provimux.exe` |
| Windows, Arm | `provimux_<version>_windows_aarch64.zip` | `provimux.exe` |
| Linux, x64 | `provimux_<version>_linux_amd64.tar.gz` | `provimux` |
| Linux, Arm | `provimux_<version>_linux_aarch64.tar.gz` | `provimux` |
| Linux, x64, portable | `provimux_<version>_linux_amd64_no-plugin.tar.gz` | `provimux` |
| Linux, Arm, portable | `provimux_<version>_linux_aarch64_no-plugin.tar.gz` | `provimux` |
| FreeBSD, x64 | `provimux_<version>_freebsd_amd64.tar.gz` | `provimux` |
| FreeBSD, Arm, no plugins | `provimux_<version>_freebsd_aarch64_no-plugin.tar.gz` | `provimux` |

`<version>` is the Provimux version, for example `8.1.8-pmx.2`; `checksums.txt` in each release lists the SHA-256 of
every archive. The default Linux builds need glibc 2.17 or newer; the Linux `_no-plugin` builds also run on musl-based
or older systems such as OpenWrt. `_no-plugin` builds do not support plugins.

An archive holds the binary, `config.example.yaml`, the READMEs and the license, and no `config.yaml`: Provimux
stops at start without one. On macOS or Linux, for example the Apple silicon build:

```bash
mkdir provimux && cd provimux
curl -fLO https://github.com/ngvoicu/provimux/releases/download/v<version>/provimux_<version>_darwin_aarch64.tar.gz
tar -xzf provimux_<version>_darwin_aarch64.tar.gz
cp config.example.yaml config.yaml
chmod 600 config.yaml
```

In `config.yaml`, set the management key (`management.secret-key`) and at least one client key of your own under
`access.api-keys`, as for [Homebrew](#homebrew). Then start it, and in a second terminal check that it accepts your
client key:

```bash
./provimux --config config.yaml
curl -fsS http://127.0.0.1:8317/v1/models -H "Authorization: Bearer <your client key>"
```

`{"data":[],"object":"list"}` means it works; Ctrl+C stops it. On Windows the same steps use `provimux.exe` and
`copy config.example.yaml config.yaml`. The binaries are not notarized: on macOS, an archive downloaded with a browser
is quarantined and Gatekeeper refuses the binary; `curl` as above does not quarantine it (or run
`xattr -d com.apple.quarantine provimux`). To run it as a service, use your system's service manager, or
[Homebrew](#homebrew), whose service does it for you.

### From source

With Go:

```bash
git clone https://github.com/ngvoicu/provimux
cd provimux
go build -o provimux ./cmd/server
./provimux --config /path/to/your/config.yaml
```

A fresh checkout has no `config.yaml`, only `config.example.yaml`. Pass your config with `--config`, or copy the
example (`cp config.example.yaml config.yaml`), edit it, and start with `--config config.yaml`.

For logins and the configuration reference, CLIProxyAPI's
[documentation](https://github.com/router-for-me/CLIProxyAPI#readme) applies; `config.example.yaml` in this
repository includes the Provimux options.

### Restarts and upgrades

To upgrade a Homebrew install and verify the service answers:

```bash
brew update
brew upgrade ngvoicu/tap/provimux
brew services restart provimux
curl -fsS http://127.0.0.1:8317/v1/models -H "Authorization: Bearer <your client key>"
```

Your config, logins and history stay as they are. The `curl` command prints your JSON model list only when the new
process is up and accepts your key.

- `brew upgrade` installs the new version while the old service keeps running; `brew services restart` switches over.
- On error, check the service log at `$(brew --prefix)/var/log/provimux.log`.
- The restart drains automatically: the old process takes no new connections, lets answers in flight finish (up to 25
  seconds, below), and exits so the new version can start. A client that retries reaches the new process.

**A restart lets answers in flight finish.** On any stop or restart, Provimux waits up to 25 seconds for active HTTP
answers to finish, or exits right away if none are running. Existing installs get this automatically with no config
change.

To change the wait, set `server.restart-drain-seconds` to a whole number from 0 to 30 (`0` turns waiting off):

```yaml
server:
  restart-drain-seconds: 0
```

<details><summary>Details: stop behaviour, exclusions, and clamping</summary>

- Applies on `brew services restart provimux`, `docker stop`, a systemd stop, and Ctrl+C.
- A `shutdown-timeout` of 0 no longer means no wait; one set above 25 still gives its longer wait.
- New connections are refused during the wait; a client that retries reaches the new process.
- Not waited for: Responses WebSocket turns (used by Pi and the Codex CLI on some routes) and answers through the AI
  Studio relay.
- Anything still running when the wait ends is cut. A second Ctrl+C does not shorten the wait.
- Values above 30 are clamped to 30 and values below 0 to 0, with a warning in the log.

</details>

**Your service manager must allow at least that long.**

- **Homebrew:** allows 40 seconds from Homebrew 6.0.13 (older versions fall back to launchd's own limit, about 5
  seconds on macOS 27).
- **Docker:** kills a container after 10 seconds by default. Increase it with `docker stop -t 40`,
  `docker run --stop-timeout 40`, or `stop_grace_period: 40s` in Compose.

### Uninstall

```bash
brew services stop provimux
brew uninstall ngvoicu/tap/provimux
```

That removes the program. What it made stays, so that a reinstall finds it:

| What | Where (the defaults) |
|---|---|
| The config: provider keys, client keys, the management key | `$(brew --prefix)/etc/provimux.conf` |
| The console Provimux downloaded, and the model lists, readings and prices it keeps | `$(brew --prefix)/etc/static/`, `$(brew --prefix)/etc/model-lists/`, `$(brew --prefix)/etc/readings/` (beside the config) |
| The service log | `$(brew --prefix)/var/log/provimux.log` |
| Logins (one credential file each), Savings history and the rest of the state (`kv.db`, `kv.db.affinity`, `kv.db.affinity-key`, `provimux-answered.v1`), and a `logs/` folder when there are request or error logs | the auth folder, `oauth.auth-dir` in the config: `~/.cli-proxy-api` |

To delete what is Provimux's alone (`rm -i` asks before it removes each file):

```bash
rm -i "$(brew --prefix)/etc/provimux.conf" "$(brew --prefix)/var/log/provimux.log"
```

The folders `etc/static/`, `etc/model-lists/` and `etc/readings/` belong to whatever config sits in `$(brew --prefix)/etc`: another
gateway with its config there, such as CLIProxyAPI's own formula (`cliproxyapi.conf`), uses the same `static/`. Look
first, and delete them by hand only when no other gateway's config is there:

```bash
ls "$(brew --prefix)/etc"/*.conf "$(brew --prefix)/etc/static" "$(brew --prefix)/etc/model-lists" "$(brew --prefix)/etc/readings"
```

Delete the auth folder only when nothing else uses it (next section); otherwise delete only the login files you made
through Provimux.

### The auth folder, if you also run CLIProxyAPI

Provimux's default auth folder, `~/.cli-proxy-api`, is CLIProxyAPI's default too. When CLIProxyAPI (or another build
of it) runs on the same machine under the same user with its default, both use the folder: each sees the other's
logins, and their state files sit side by side. To tell, list the programs with files open in it (a running gateway
keeps its `kv.db` open), and look for `auth-dir` in the other install's config:

```bash
lsof +D ~/.cli-proxy-api 2>/dev/null | awk 'NR > 1 { print $1, $2 }' | sort -u
```

Any program there besides `provimux` shares the folder. To give Provimux one of its own, set it in
`provimux.conf`, then restart and sign in to your logins again (or, with Provimux stopped, copy the login files you
want to keep into the new folder):

```yaml
oauth:
  auth-dir: "~/.provimux"
```

Provimux creates the new folder readable by you alone. The old folder keeps what Provimux wrote there before.

### Your accounts

Add API keys under `api-keys` in your config: `claude` (Anthropic), `codex` (OpenAI), `gemini`, `vertex`, `xai`,
`meta`, and `openai-compatibility` for OpenRouter and other OpenAI-compatible services. For a company, use API keys and
cloud accounts (for example Vertex), billed to the company under its own agreement with the provider. Give a key a
`priority` to set the order in which keys of one model are tried, and `models` rows with an `alias` to make
[virtual models](#virtual-models).

This example puts two keys behind `opus`, trying your Anthropic key (`priority: 10`) before
[OpenRouter](#openrouter-built-in) (`priority: 0`). When the Anthropic key is rate-limited, cooling down, or fails to
answer (after [one quick retry on overload](#an-overloaded-provider-does-not-cost-you-your-first-account)), OpenRouter
takes over and receives your chat — see
[which account serves each model](#which-account-serves-each-model-and-which-one-answered) and
[going back to your first account](#a-conversation-that-fell-back-goes-back-by-itself).

```yaml
api-keys:
  claude:
    - name: anthropic
      priority: 10
      keys:
        - api-key: "sk-ant-..."
      models:
        - name: claude-opus-5-5
          alias: opus
  openai-compatibility:
    - name: openrouter
      priority: 0
      base-url: https://openrouter.ai/api/v1
      keys:
        - api-key: "sk-or-v1-..."
      models:
        - name: anthropic/claude-opus-5.5
          alias: opus
```

Logins: see [Subscription logins](#subscription-logins).

## For a team

Your API keys behind one self-hosted endpoint, a client key per person. For a team, credentials billed to the
company; a subscription login only as its provider's terms allow. Run Provimux on a server the team can
reach, with [Homebrew](#homebrew), a [release archive](#release-archives) or the [Docker image](#docker) each release
publishes (`ghcr.io/ngvoicu/provimux`), and point everyone's tools at `http://<your-server>:8317`. It listens on every
interface by default (`server.host: ""`), and says so in the log at start; `server.host: "127.0.0.1"` keeps it to the
machine itself.

- **One client key per person**, under `access.api-keys`. Each person's tools send their key as
  `Authorization: Bearer <key>`. Removing a key from the list shuts out only that person, and removing the last key
  shuts out everyone: an empty list refuses every request (401). The change applies when the file is saved, without a
  restart.
  [Savings](#savings-cost-estimates-by-model-and-client-key-and-what-prompt-caching-was-worth) shows each key by its last 4 characters
  (for keys of 16 characters or more), so give every key a different ending.

  ```yaml
  access:
    api-keys:
      - "replace-with-a-long-random-key-1"
      - "replace-with-a-long-random-key-2"
  ```

- **No client keys, on your own machine only.** `access.allow-unauthenticated: true` answers requests without a
  client key. Provimux checks it at start against the address it really binds: only a loopback one (`127.0.0.1`,
  `::1` or `localhost`); on any other, the default included, it refuses to start and says why. A reload that changes
  the setting is logged as needing a restart and changes nothing until then.

  ```yaml
  server:
    host: "127.0.0.1"
  access:
    allow-unauthenticated: true
  ```

- **Home mode.** A Home node answers requests without a client key, so it starts on a listener other machines can
  reach only with `home.allow-lan: true` (`-home-allow-lan` with `-home-jwt`); on loopback nothing changes.
- **The console from other machines.** Until `management.allow-remote: true`, the management API and the console
  answer only requests from the server itself. Every request, local or remote, needs the management key,
  `management.secret-key` (hashed on startup; while it is empty the management API is off), and five wrong keys from
  one address block that address for 30 minutes. Give the management key only to whoever runs the server: it can
  read and change the whole config, every client key included.
- **TLS.** Client keys and the management key travel with every request, so outside a network you trust, serve
  HTTPS: either Provimux's own `server.tls` (`enable: true`, with `cert` and `key` as paths to PEM files), or a
  reverse proxy in front of it. Behind a reverse proxy on the same machine, every request reaches Provimux from
  127.0.0.1 and the console would count it as local: set `server.trusted-proxies` to the proxy's address so that
  Provimux uses the client's real address.

The curl examples below use `$PROVIMUX` for the server's address (`http://127.0.0.1:8317` on the same machine).

## The console: provimux-ui

Provimux's web console is [provimux-ui](https://github.com/ngvoicu/provimux-ui), the CLI Proxy API Management Center
in the providers.dev look, with Provimux's own pages: **Accounts**, every API key (and any login) in one list, with
its state and its priority (Working means the key is on and Provimux has recorded no cooldown or refusal for it,
not that a call to it succeeded: a key nobody has used yet shows Working); **Models**, every model name you can send, with the keys that serve it in the
order Provimux tries them, the cooldowns it recorded and where each list comes from, your virtual models, and the switch
[Serve only virtual models](#serve-only-virtual-models); **Savings**, cost estimates by provider, model and client key, and
what prompt caching was worth; and **Restarts**, what a stop, a restart or an upgrade does to answers in flight and
conversations under way, with live controls for `server.restart-drain-seconds` and
`routing.session-affinity-persist`. The original's pages stay one click away, under Advanced settings.
[Its README](https://github.com/ngvoicu/provimux-ui/blob/main/.github/README.md#provimuxs-own-pages) describes each
page.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="provimux/media/console-models-dark.png">
  <img alt="The console's Models page (earlier screenshot using the previous Names and Serve only my names labels, now Virtual models and Serve only virtual models), beside Excluded models (0). The sidebar reads Provimux by providers.dev and lists Accounts, Routing, Models, Savings and Advanced settings under Gateway. A card Serve only my names, switched off: Off: all 41 names are served, 13 of them yours. Chips read 41 names, 13 of yours, 4 served by more than one account, 2 cooling down, 1 needs a look. The section Your names: opus, served by a Claude subscription, 1840 requests in 30 days; claude-opus-5-5, 4 accounts, served in this order by a Claude subscription at priority 10, a Devin subscription at priority 5 that is cooling down, and a Claude API key and OpenRouter sharing priority 0; terra, served by a Codex subscription; sonnet, marked Needs a look, with a second route Provimux ignores because the login type already uses the name; haiku, served by a Claude API key." src="provimux/media/console-models-light.png">
</picture>

Nothing to install: Provimux downloads the latest provimux-ui release by itself, at startup and every 3 hours, and
installs the file only when its size and SHA-256 match what GitHub's release API lists for it; with no SHA-256 there,
it installs nothing. Only when no console is installed yet and GitHub's API cannot be reached does it take the file
from the release's download address instead, checked against the release's `checksums.txt`. A config that still
names the original console (`management.panel-github-repository`) gets provimux-ui too. Open
`http://127.0.0.1:8317/management.html` on the server itself and sign in with your management key
(`management.secret-key` in your config; while it is empty, the management API is off). From another machine the
page opens, but the sign-in is refused until `management.allow-remote: true` ([For a team](#for-a-team)). To keep a
console version, turn the updates off with `management.disable-auto-update-panel: true`.

## Versions and releases

A Provimux version names the CLIProxyAPI release it is built on: `v8.0.79-pmx.1` is CLIProxyAPI 8.0.79 with Provimux
build 1.

The owner makes each release by hand. After CLIProxyAPI publishes one, Provimux's changes are moved onto it, built and
tested, then tagged `v<base>-pmx.1`. The tag starts a workflow that builds and publishes the release archives and the
Docker image; the Homebrew formula follows. [.github/provimux/SYNC.md](provimux/SYNC.md) describes the whole process, and
[.github/provimux/CHANGELOG.md](provimux/CHANGELOG.md) lists Provimux's own changes.

The startup banner and the `X-CPA-VERSION` response header show the Provimux version, with the CLIProxyAPI release it
is based on. The version sent to providers is CLIProxyAPI's (`8.0.79` in this example), so providers see the same
client as with CLIProxyAPI.

## Features in detail

### OpenRouter built in

**What you get.** An OpenRouter key works like a built-in provider: prompt caching for models that cache only when
asked (Claude among them), one conversation kept on one upstream so its cache keeps being read, and each model's real
context window, output limit and reasoning levels.

**Why it matters.** Through a plain OpenAI-compatible entry, a Claude model on OpenRouter is cached only when the
client itself sends OpenAI chat-format requests with `cache_control` markers: CLIProxyAPI forwards those as they are.
A Claude-format client's markers are lost when its request is translated, and a client that sends no markers gets
none, so every such request pays for the whole prompt. Every model also gets the same generic limits and the levels
low, medium and high, with `max` lowered to `high`.

![A diagram titled "An openai-compatibility entry whose base URL is openrouter.ai". On the left, "Your client sends": POST /v1/chat/completions with model anthropic/claude-opus-5.5 and four messages, system "You are a coding agent…", user "Read main.go", assistant "…" and user "Now add a test", with plain string contents. On the right, "OpenRouter receives": a header "X-Session-Id: 00000000-0000-4000-8000-000000000001", same for the whole conversation, and the same messages, where the system message and the last user message now have text parts with "cache_control": {"type": "ephemeral"}, highlighted. Below: Limits and levels, from OpenRouter's model list: context 1,000,000, output 128,000, reasoning low, medium, high, xhigh, max.](provimux/media/openrouter.png)

**How to turn it on.** Nothing to configure: any `openai-compatibility` entry whose base URL is on `openrouter.ai`
gets it.

```yaml
api-keys:
  openai-compatibility:
    - name: "openrouter"
      base-url: "https://openrouter.ai/api/v1"
      keys:
        - api-key: "sk-or-v1-..."
      models:
        - name: "anthropic/claude-opus-5.5"
        - name: "openai/gpt-6.1-terra"
```

| Part | What Provimux does |
|---|---|
| Prompt cache | A request without cache markers gets them on the last system message and on the latest user, tool or assistant message that can carry one (text, file parts and assistant prefills). An OpenAI chat-format request that already has markers keeps them where your client put them, as CLIProxyAPI does; Provimux adds none, though for `openai/*` models it may add `mode: "explicit"` to the request's `prompt_cache_options` (next row). A Claude-format request loses its markers in translation, so it gets Provimux's: a marker your client put on an early user message ends up on the last turn instead, and a 1-hour lifetime asked for anywhere in the request is kept. Google's models (`google/…`, `~google/…`) get no markers from Provimux, because OpenRouter bills a marked Gemini turn twice, as a cache read and as a cache write; markers your client put in an OpenAI chat-format request stay. |
| OpenAI cache lifetime | For `openai/*` models, a client's `prompt_cache_options.ttl` (for example `"12h"`) is sent the way OpenRouter applies it, with `mode: "explicit"`; a `mode` the client sent is kept. |
| Session | An `X-Session-Id` header, stable for the conversation, so OpenRouter keeps it on one upstream. An `X-Session-Id` set in the entry's `headers` in your config wins, then your client's own `X-Session-Id`, then the one Provimux derives. No `X-Session-Id` is sent only when all three are absent: no header in your config, no header from your client, and no session Provimux can derive from the conversation. |
| Limits | OpenRouter's public model list is fetched in the background and refreshed; each entry gets its context window and output limit from it. `max-context-length` in your config still wins. |
| Reasoning levels | The model's own levels (for example `low` to `max`), when your config sets no `thinking` for it. |
| Owner | `owned_by` is the model's vendor (`anthropic` for `anthropic/claude-opus-5.5`), not the entry's name. |

### The longer prompt cache on OpenAI API keys

**What you get.** A client that asks for a longer prompt-cache lifetime on an OpenAI API key gets it:
`prompt_cache_options.ttl` (for example `"12h"`) is forwarded on Codex API-key credentials. OpenAI's default is 30
minutes on GPT-5.6 and later.

**Why it matters.** CLIProxyAPI removes `prompt_cache_options` for every Codex credential. That is required for
ChatGPT logins, which answer 400 to it, but an API key supports it.

**How to use it.** Send it in a Responses request; nothing to configure.

```json
{ "model": "gpt-6.1-terra", "prompt_cache_options": { "ttl": "12h" }, "input": "…" }
```

Only `ttl` is carried, and only when the client sends it as a non-empty string and the request arrives in the
Responses format. No default is added. Subscription logins are unchanged.

### Which account serves each model, and which one answered

**What you get.** The OpenAI-format model list can tell you, for each model, which of your accounts serve it: the
provider, whether it is an API key (`apikey`) or a login (`oauth`), its priority, and for an API key the
host it calls. Every response served by an account then says which account answered it.

**Why it matters.** The same model can be reached through more than one account, and accounts differ in limits,
prompt-cache lifetime and price: a Claude API key keeps the prompt cache for five minutes unless the request asks for
an hour, and an OpenRouter key bills at OpenRouter's prices. Without this, a client behind the proxy cannot tell which
one it is using.

![A terminal (earlier screenshot showing the legacy ?include=accounts query parameter, superseded by the X-Provimux-Protocol: 3 header described below). The first command is curl 'http://127.0.0.1:8317/v1/models?include=accounts' piped to jq, printing each model id and its accounts. claude-opus-5-5 has two: {"provider":"claude","kind":"oauth","priority":10}, highlighted as the one tried first, and {"provider":"claude","kind":"apikey","priority":0}. gpt-6.1-terra has one: {"provider":"codex","kind":"oauth","priority":0}. anthropic/claude-opus-5.5 has one: {"provider":"openai-compatible-openrouter","kind":"apikey","priority":0,"host":"openrouter.ai"}. The second command sends a chat completion with curl -si and greps the X-CPA-AUTH-KIND header: "X-Cpa-Auth-Kind: oauth", highlighted.](provimux/media/model-accounts.png)

**How to use it.** Nothing to turn on.

- `GET /v1/models` with header `X-Provimux-Protocol: 3` returns `gateway_protocol: 3` and adds an `accounts` array to
  every model, highest priority first, so the first entries are the ones Provimux tries first (with response header
  `Cache-Control: private, no-store`). Without `X-Provimux-Protocol`, native model lists are unchanged: stock OpenAI,
  Codex (`/v1/models?client_version=…`) and Claude-format lists carry no `accounts`, and legacy `?include=` query
  parameters are ignored. Any other `X-Provimux-Protocol` value, or negotiated `GET /v1/models` in Home mode (or on a
  `/v1/models/<id>` detail route), returns HTTP `406`. Each row's `forecast` object holds the account marker and entry
  forecast fields (or `null` when marker disclosure is off, e.g. `models.answered-by: false`); no price, lifetime or
  limit is passed there ([Prices and cache lifetimes for your tools](#prices-and-cache-lifetimes-for-your-tools)).
- Each account has `provider`, `kind` (`oauth`, `apikey`, or `unknown`), `priority`, `host`, and `forecast`. For an API
  key with a configured base URL, `host` is its lower-case hostname even when you gave the entry another name
  (`openrouter.ai` for an entry called `openrouter`, `my-router` or anything else); otherwise `host` is `null`. A
  credential's own email, file and key fields are left out. The name you chose for an OpenAI-compatible entry is shown:
  its `provider` is `openai-compatible-<name>`, so clients that can read the model list see that name, including an
  email if you named the entry with one.
- A response served by an account (a completion, for example) carries an `X-CPA-AUTH-KIND` header (`oauth` or
  `apikey`), an `X-CPA-AUTH-PROVIDER` header (its `provider`, as in the model list) and, for an API key with a base
  URL, an `X-CPA-AUTH-HOST` header, for the account that answered, next to CLIProxyAPI's `X-CPA-TRACE-ID`. The model
  list itself has no such header. When a request is retried on another account before the answer starts, the header names the one that
  answered. Browsers can read it, like the trace ID.
- On the Codex WebSocket (`/v1/responses`), which has response headers only once per connection, each turn's
  `response.created` event carries `"cpa_auth_kind": "oauth"` or `"apikey"`, with `cpa_auth_provider` and
  `cpa_auth_host` beside it.

```bash
PROVIMUX=http://127.0.0.1:8317   # on the same machine; from another machine, use the server's address
curl -s "$PROVIMUX/v1/models" -H "Authorization: Bearer $KEY" -H "X-Provimux-Protocol: 3"
```

Priorities are CLIProxyAPI's: set `priority` on an API-key entry, or in a login's file, and the higher value is tried
first. For example a Claude API key at `10` and a second Claude API key at `0`: the first is tried first, and the
second takes over while the first has a cooldown recorded.

### Which account answered

Every answer now says which of your accounts gave it, even when you have two of the same kind, and says nothing
about that account. Each account gets a marker: the same on every answer it gives, different from every other
account's. Its e-mail, key, file name or the provider's id for it cannot be read from the marker.

It is on, with nothing to edit. `models.answered-by: false` turns it off; the `X-CPA-AUTH-*` headers stay as they
are either way.

```yaml
models:
  answered-by: false
```

- A response served by an account carries an `X-Provimux-Account` header, next to `X-CPA-AUTH-KIND`. On the Codex
  WebSocket, each turn's `response.created` event carries `provimux_account` beside `cpa_auth_kind`. An answer that
  names no account, an error for example, carries neither.
- `GET /v1/models` with header `X-Provimux-Protocol: 3` gives each account its marker at `accounts[].forecast.account`
  (when `models.answered-by` is on; when off, `forecast` is `null`), so you can find the row that answered.
- A marker is `a.` or `s.` followed by 20 lower-case letters and digits, for example `a.k3v7qz2m5xw4hn6tb2rc`.
- `a.` means the marker is made from the account as its provider names it: two equal `a.` markers are one account.
- `s.` means Provimux does not hold the provider's own name for the account (a Kimi login, an AI Studio connection,
  a Claude login without an organisation id, for example), so the marker names this one login or key, and two
  different `s.` markers may still be one account.
- A browser on another site can read the header when the response already lets it read other headers.
- Markers stay the same across restarts and upgrades: the key they are made with is kept in the gateway's store
  file (`server.kv-store`, on by default). If that file is lost or deleted, every account gets a new marker. With
  the store turned off, the markers change at every restart.
- In Home mode nothing is sent: no header and no WebSocket field, whatever the switch, and negotiated
  `GET /v1/models` (`X-Provimux-Protocol: 3`) returns HTTP `406`.

### Which model entry answered

A tool behind Provimux can know the price and the cache lifetime of what really answered. When Provimux can map the
upstream request, an answer names the providers.dev entry of the model the account received, for example
`anthropic/claude-opus-5-5`. The tool looks the
entry up on providers.dev and has the price and cache lifetime that apply, without knowing the provider and without
guessing from the model's name.

One name can reach your Anthropic key, OpenRouter or another account, and an alias or a rule can change the model on
the way.
So Provimux reads the entry from the request it sent; it never predicts it.

- **On each answer**, next to `X-Provimux-Account`: `X-Provimux-Entry` (`<provider>/<model>`),
  `X-Provimux-Model-Sent` (the model id Provimux sent), and `X-Provimux-Model` with `X-Provimux-Model-Basis:
  not-confirmed` (the vendor's answer has not confirmed it). On the Responses WebSocket the same values are fields
  of each turn's `response.created` (`provimux_entry`, `provimux_model_sent`, `provimux_model`,
  `provimux_model_basis`). A turn the gateway itself sends upstream over a WebSocket (a Codex login with
  `websockets: true`) names the account and no entry.
- **Before an answer**, `GET /v1/models` with header `X-Provimux-Protocol: 3` gives each account row
  `forecast.answered`: up to four deduplicated `<provider>/<model>` entry refs that account's answers for that model to
  your key named, newest first (`[]` when none is recorded yet; answers without an entry are omitted from
  `forecast.answered`). Another key's answers are not on your rows. It is a record, not a promise: take the answer's
  own `X-Provimux-Entry` (or, on a negotiated `X-Provimux-Protocol: 3` inference request, its
  `provimux.answered_attempt` receipt's `entry`) as soon as there is one. Provimux keeps the underlying record in
  `provimux-answered.v1` in the auth folder, so it survives a restart, and drops an item after 90 days.
- **No entry** is a normal answer: Provimux's own map has no row for where the request went, or Provimux could not
  be certain which request answered. The account is still named. Show no price rather than a guess. A named entry
  says where the model would be on providers.dev, not that providers.dev lists it.
- **Plugins.** Once a plugin serves a provider, that provider's answers name the account and no entry until
  Provimux restarts. A login a plugin made names no entry either.
- **Only in Provimux as shipped.** A program built from Provimux's code gets the account marker and nothing more.

**Known limits.**

- An answer can come without its entry if, while it runs, you load a plugin for its provider and add a login of
  that provider. The entry is missing, never wrong; the next answer names it.
- A record file Provimux cannot read is replaced at the next answer; what it held is lost.
- Two Provimux on one auth folder share that file: after a restart, each reads the one written last.

**How to turn it off.** `models.answered-by: false` turns the entry and `answered` off with the account marker
(`forecast` becomes `null` on `GET /v1/models` with `X-Provimux-Protocol: 3`). In Home mode nothing is sent.

### Prices and cache lifetimes for your tools

A tool behind Provimux can know what the account that answered costs and how long its prompt cache lives, without
knowing any provider. Provimux tells it **which providers.dev entry** a model is on each account; the tool reads that
entry's price, cache lifetimes and limits from [providers.dev](https://providers.dev/docs/api/#reading) itself, as
published:

```bash
curl -s "$PROVIMUX/v1/models" -H "Authorization: Bearer $KEY" -H "X-Provimux-Protocol: 3"
```

- **What comes back (gateway protocol 3).** Responds with `Cache-Control: private, no-store`, `"object": "list"`,
  `"gateway_protocol": 3`, and per-model `accounts[]` in priority order. Each account row carries `provider`, `kind`,
  `priority`, `host` (string or `null`), and `forecast` (`null` when marker disclosure is off, e.g.
  `models.answered-by: false`). When present, `forecast` carries `gateway_protocol` (`3`), `account` (the account
  marker), `model` (the requested model id), `answered` (up to four deduplicated `<provider>/<model>` entry refs your
  own key's answers from it named, newest first), `expected` (the entry Provimux expects for that model on that account
  where nothing between the route and the wire can change it, else `null`), `adds` (the cache default Provimux applies
  to an ordinary conversation turn), and `billing_mode` (`"included"`, `"usage_credits"`, or `null` — the latest
  affirmative billing mode observed for that credential generation and model).
  When cloaking is on, the Claude executor lists `{"cache.retention": "1h"}` for an explicit `cloak.cache-ttl: 1h`,
  including on usage credits. With the setting unset, a Claude Code fingerprint gets the same default until
  Anthropic reports that the account is drawing on usage credits. The listing shows `{}` once credits are confirmed
  with the setting unset, when cloaking is off, or when the setting is `5m`. A caller can set its own cache markers.
  Probes, title helpers, and subagents without the 1-hour opt-in get no added hour. No price, lifetime or limit is passed.
- **`adds` is `null`, unknown, on the accounts a payload rule of your configuration can reach a request's cache
  fields on** (Claude's `cache_control` or its ttl, OpenAI's and Codex's `prompt_cache_options` or
  `prompt_cache_retention`): such a rule can send a lifetime the client never asked for. Which accounts it reaches is
  judged by the protocol the rule names, never by model name, and the statement is the same on every model of the
  account. A Claude, Codex, OpenAI-compatible or Meta account states its own value when every such rule names, on each
  of its model entries, a protocol that kind never uses. Under such a rule every other kind stays `null`, and so does
  every account when an entry of the rule names no protocol or the rule has no model entry: to narrow a rule, give it
  a protocol. A statement is as fresh as the list it was read from: after a configuration change, read the list
  again. A tool takes `null` as unknown and refuses a paid action on it.
- **The hour `adds` states is what Provimux adds to the cache breakpoints that carry no ttl.** A ttl the client wrote
  itself is not always sent as written: with the default cloaking, a client's own `5m` on its first tool left both
  lists saying `1h` and the request with no hour at all (design 5.2, known limitation).
- **From an answer to its entry.** Each answer's `X-Provimux-Entry` (or, on a negotiated `X-Provimux-Protocol: 3`
  inference request, the terminal `provimux.answered_attempt` receipt's `entry`) names it. Before any answer, take the
  first account's `forecast.answered`, else its `forecast.expected`.
- **`expected` is never a guess.** It is `null` wherever the executor still decides the host or the model (Antigravity,
  Devin, Vertex, Copilot, Meta, Kimi), where a payload rule can reach the model, where the account sets its own `Host`
  or credential header, over an upstream WebSocket, for a virtual model with several provider models on one account, for
  a request that sends no model, and wherever a plugin took part. Reading the list moves no routing.
- **The model lists use the same entries.** The Claude, Gemini, Codex client and Grok Shell lists, and the console's
  routes, give a model's window, output limit, levels and kinds of input from the entries its routes name, read by
  providers.dev's rules; where none is named, or one account serving the name names none, they say nothing (`null`,
  no level, or left out): no more 200,000 and 64,000 by default, and no value from the bundled catalog, a vendor's
  list or Home. What is sent upstream is unchanged.
- **Nothing changes for a client that does not ask.** Without `X-Provimux-Protocol`, native model lists are unchanged;
  the header is consumed at ingress and never forwarded upstream.
- **Protocol 3 is the only one.** Legacy `?include=` query parameters, `"contract": 2`, and contract 1
  (`GET /v8/management/provimux/figures`) are gone; any `?include=` query value on `/v1/models` is ignored like any
  unknown parameter. An unsupported `X-Provimux-Protocol` value (anything other than a single `"3"`), or negotiated
  `GET /v1/models` in Home mode, returns HTTP `406`. Negotiated inference requests (`X-Provimux-Protocol: 3`) also
  replace `X-Provimux-*` credential headers with `X-Provimux-Request-Id` and a terminal `provimux.answered_attempt`
  receipt. `pi-provimux` and `pi-cache-keeper` use protocol 3.
- **The contract** is [`openapi.yaml`](provimux/design/prices-and-cache/openapi.yaml), with example answers beside it.

**How to turn it off.** `models.published-lists: false` keeps Provimux from contacting providers.dev at all: no
entries held, and no limits in the model lists. `models.answered-by: false` removes the
entries from answers and rows.

```yaml
models:
  published-lists: false
```

<a id="savings-what-prompt-caching-was-worth-and-what-each-key-cost"></a>

### Savings: cost estimates by model and client key, and what prompt caching was worth

**What you get.** Provimux adds up every request into daily totals, kept in the local store across restarts, and
values them at public list prices. `GET /v8/management/provimux/savings` answers, for a range of days: tokens by
bucket (uncached input, cache reads, cache writes with their 5 minute and 1 hour parts, output, reasoning), the cache
hit rate, the estimated cost, the cost without the cache and the worth of prompt caching (the difference, at API list
prices), and the cost an upstream reported (OpenRouter's `usage.cost`). Breakdowns by day, month, provider, host,
model, client key and account kind (`apikey` or `oauth`) come in the same call. The console's Savings page reads it.

**Why it matters.** It estimates what your requests cost: per provider and host, per model and per client key, at
list prices and, on OpenRouter, as OpenRouter reported it; and what prompt caching was worth. Two keys of one provider
and host are counted together.

**How to use it.** Nothing to turn on: recording starts with the management routes (a management key is
configured) and needs the local store (`server.kv-store`, on by default) to survive a restart. Removing the
management key later hides the endpoint (404) but recording continues: the totals stay in your own local store.

- A request is one usage record: one attempt at one upstream; a retried request counts once per attempt. It counts
  under the provider of the account that served it (a Kimi login stays `kimi`, also on its Claude Messages route).
- A day is the server's local calendar day (`TZ`; see [Docker](#docker)). The answer names the zone and the server's
  today.
- Savings v2 values each recorded attempt as an individual receipt using conditional rates captured from the
  providers.dev reading snapshot (`prices.rates` is `"conditional"`; `"base"` applies only to legacy v1 days).
  Conditional evaluation accounts for each request's observed facts (such as prompt-size tiers, region, service tier,
  and cache-write lifetime, including OpenAI's 30 minutes and 12 hours). Each total and row reports three separate
  covered sums under `valuations` (summing only receipts whose components are known, never treating unknown amounts as
  zero): `valuations.charged` (`$0` when confirmed included in a subscription plan, listed rate for per-use billing),
  `valuations.reference` (comparison API list rates when published, such as for subscription traffic), and
  `valuations.listed` (the answering entry's own conditional list rates). Requests whose routing facts, billing mode,
  rate, or reference cannot be determined are counted and explained under `unknown_reasons` (and legacy `estimate`
  retains `unpriced_reasons`). The saving subtracts the cache-write premium and can be negative. For subscription
  requests, caching saves quota rather than money, and the reference API value is not what the subscription saved.
- **No extra request:** the prices come from the providers.dev entries Provimux already holds (`models.published-lists`).
  OpenRouter's list is no longer downloaded.
- A client key appears as an id only this server can compute (an HMAC with a secret in the local store) and, for a key
  of 16 characters or more, its last 4 characters. No response, log or stored value carries a key, a token, an auth
  ID, an account email or a base URL beyond its host. Stock CLIProxyAPI answers 404 on the path.
- Rows count a request under the model the account ran: a virtual model's traffic under the provider model, without an
  account's prefix. `include=requested_models` adds `requested_models`: requests and tokens by the name the client
  sent (a virtual model, a prefixed name, without a thinking suffix, in the case it was sent), over the whole range, filters
  aside. It is recorded since the version that added it; `requested_models.from` is the first day that has it, and
  earlier days count only in the rows. Names recorded before the version that kept their case are lower case: a
  tool that sent `B-Coder` then shows as `b-coder`, which Serve only virtual models (exact names) does not take for `B-Coder`. Nothing else in the answer changes.

The contract is [`openapi.yaml`](provimux/design/savings/openapi.yaml), with example answers next to it.

```bash
curl -s "$PROVIMUX/v8/management/provimux/savings?period=month&group=kind&group=key" \
  -H "Authorization: Bearer $MANAGEMENT_KEY"
```

### Model lists for API keys

**What you get.** An API key with its own `models` list (every `openai-compatibility` entry, and Claude, Codex,
xAI, Meta and Gemini keys with rows) keeps that list up to date by itself. The key offers:

1. every row of its `models` in `config.yaml`, exactly as written: name, alias and every setting;
2. plus every model its service lists that no row already names, under the service's own id;
3. minus its `excluded-models`.

An `openai-compatibility` entry with no rows offers its service's whole list. Before, such a list changed only
when you pressed "Get the list from …" in the console and saved; that button stays, and is how a model gets an
alias or its own settings.

**Why it matters.** Services such as OpenRouter add models every week. An eligible key discovers them after a
successful refresh of its list (a failed refresh keeps the last good list), and a model the service retires goes
with its next successful list, unless a row of yours names it: rows are
never dropped, and the console marks a row the service no longer lists.

**Upgrading: what changes.** It is on by default, so after you upgrade, each eligible key with rows (Claude, OpenAI,
xAI, Meta and Gemini keys; Vertex and Interactions keys are never asked) starts offering its service's other models
after its first successful refresh. When one of them is a model another of your accounts also serves (an OpenAI key listing
a model another key or a login already serves), requests for it are shared between them at equal `priority`, and
the key's share is paid per token. The controls:

- `priority` on the key or the login, as before: the higher one is used first;
- `excluded-models` on the key, with wildcards (`gpt-5.5*`, `x-ai/*`, `text-embedding-*`); `openai-compatibility`
  entries have it too now, and it applies after the refresh, so taking a model out of `models` no longer keeps it
  out: `excluded-models` does;
- `fixed-models: true` on the key (or its group under `api-keys:`): it offers exactly its rows and its service is
  never asked. Vertex and Interactions keys accept it and are never asked anyway. Set it with the console or a
  `PUT` of the key list; the older per-entry `PATCH` endpoints do not take it.

```yaml
openai-compatibility:
  - name: openrouter
    base-url: https://openrouter.ai/api/v1
    excluded-models: ["x-ai/*", "text-embedding-*"]
    # fixed-models: true   # offer exactly the rows below; never ask OpenRouter for its list
    models:
      - name: anthropic/claude-opus-5.5
        alias: or-opus
```

The **Model lists** endpoint below shows, per key, which models it learned from its service (`key.learned`) apart
from its rows, and which rows its service no longer lists (`key.unlisted`). The console's Models page shows every
account serving a model, and marks a model a key learned.

- The request is the one the console's button sends, to the host you configured for the key, with that key, its
  headers and its proxy: `<base-url>/models` for an `openai-compatibility` key (once more without the key and headers
  when the service answers 401 or 403, for services whose list is public), `/v1/models` for Claude (with
  `anthropic-version`), Codex, xAI and Meta keys, every page of `/v1beta/models` for a Gemini key on its own host.
  A Gemini key on Google's own host already had its list read: it is now added to the rows instead of ignored.
  Vertex and Interactions keys are not asked.
- Eligible keys discover models only after a successful refresh. A refresh runs at startup, every 3 hours, on
  `POST /v8/management/models/refresh` and when a key is added or changed; 30 seconds per fetch; a failure keeps the
  last good list (or the rows) and is retried after 10 minutes; a list not refreshed for 7 days gives way to the rows.
  Each key holds its own list, so two keys of one entry can see different models. The disk cache holds a hash of the
  key, never the key.
- **Nothing is written to `config.yaml`**: the models a key learned exist only in memory and in the cache, so a save
  from the console or a reload never carries them. Requests never wait for a fetch.
- A learned model gets what a row with only its name would get: on OpenRouter, OpenRouter's window, output limit and
  reasoning efforts; on a Claude, Codex, xAI, Meta or Gemini key, the catalog's values when the catalog has the id.
  A model that needs a setting of its own (`use-max-completion-tokens`, an alias) needs a row, as before.
- A key's list never teaches the shared catalog: a gateway behind a Claude key can list anything.
- `models.live-lists: false` turns this off for every key and login. A service that lists non-chat models
  (embeddings, speech) offers them too; hide them with `excluded-models`.

### Virtual models

A **virtual model** is a model name you set in Provimux, such as `opus`: your tools ask for it like any other model.
Provimux answers it with a **provider model** (the model as an account's provider names it, such as `claude-opus-5-5`
at Anthropic or `anthropic/claude-opus-5.5` at OpenRouter) on one of your accounts, trying the accounts behind it in
your order.

CLIProxyAPI's config calls it an `alias`: an `alias` on a `models` row or an `oauth-model-alias` row defines a virtual
model. Your config sets a virtual model in one of three places:

1. the `alias` of a `models` row of an API key or an `openai-compatibility` entry, when it differs from the row's `name`;
2. the `alias` of an `oauth-model-alias` row;
3. an entry under `models.only-virtual-models.keep` (a provider model served under its own name, on every account that
   offers it).

### Serve only virtual models

**What you get.** With `models.only-virtual-models.enabled: true`, the gateway lists and serves only your virtual
models; every other model is treated as an excluded model is: it is not listed to clients, and a request for it is
refused. Your accounts keep registering exactly what they offer; the switch decides what clients see and may ask for. A
virtual model is one your config sets, and nothing else:

1. the `alias` of a `models` row of an API key or an `openai-compatibility` entry, when it differs from the row's `name`;
2. the `alias` of an `oauth-model-alias` row;
3. a name under `models.only-virtual-models.keep`: a provider model kept under its own name (`claude-opus-5-5`,
   `devin/claude-opus-4.6`, `team-a/gpt-5.5`). Exact names only; an entry with `*`, and `auto` (which clients send
   for "the first available model"), are ignored, with a warning in the log (a pattern would let tomorrow's models in
   without your word).

A virtual model under a `prefix` your config gives a key or provider entry is served too: with
`prefix: crew` on an entry and `mine` a virtual model, `crew/mine` is served. An alias written in a login's own file is
not a virtual model, and a prefix written only in a login's own file is not one the config gives: the status lists such
a name, or such a copy, with the other names, and one click on the console (or the full name under `keep`) makes it a
virtual model. So what is served follows from the saved config alone, and a request is answered from the rule of one
saved config and the name it asks for, whatever the accounts are registering at that moment.

Names are compared exactly, as a request is matched to a model: trimmed, and nothing else. `keep: [mixed-case]` does
not make `Mixed-Case` a virtual model, and a request must spell the name as you wrote it: with the switch on, `MINE` is
refused when your virtual model is `mine` (with the switch off CLIProxyAPI would also try the lower-case spelling). A
name with a thinking suffix is served when its name without it is a virtual model: `opus(high)` when `opus` is.

**Why it matters.** Logins, live lists and keys that learn their service's list offer hundreds of names. With the
switch on, your tools see your virtual models and nothing else, and a model a provider adds tomorrow stays out until
you set it.

**How to use it.**

```yaml
models:
  only-virtual-models:
    enabled: true
    keep:
      - claude-opus-5-5
```

- It is by name, not by route: every account that answers a virtual model serves it, in the same order as before.
- Applied on reload, without a restart: the rule is in force for the next list and the next request from the moment
  the reload commits the saved config; no account has to register again. `enabled: false` (or removing the key)
  brings every model back, and `keep` stays for the next time. Removing an alias from the config stops serving its
  name at that reload, even while a login still registers it. With the switch on and no virtual model in the config,
  nothing is served, and the log says so at every reload.
- A refused model gets the same HTTP 400 and `model_not_found` as an unknown model, with a message that says why:
  `model gpt-5.5 is not served: this Provimux serves only its owner's virtual models (models.only-virtual-models). Keep
  it on the console's Models page, or ask for a served model (GET /v1/models).` Every refused request gets that message
  and is counted, whether or not an account offers the name (the check reads the rule and the name, nothing else).
- Before turning it on, `GET /v8/management/provimux/virtual-models` shows your virtual models (with the ids served
  through each: its copies under a prefix your config gives, and its spellings with a thinking suffix an account
  registers) and every other model name your accounts offer (what would stop being served), with the accounts behind
  each; once it is on, also which names tools asked for and were refused (in memory, up to 256 names). It is computed
  when asked, from the rule in force and what the accounts register, with the same check every list and request
  passes; its `applied` block names the config whose rule is in force (its ETag), so a save has taken effect once that
  ETag is the one the save returned. The console's Models page uses it, with Savings' requests by the name your tools
  sent (`include=requested_models`).
- The management API and the console never depend on the switch: they are the way back. In Home mode the switch does
  not apply.
- **Upgrading from `models.only-my-names`:** the old key is rejected at startup, on reload and on config writes (HTTP
  422) with an error naming `models.only-virtual-models`. Rename the key in your config file (`enabled` and `keep` stay
  as they are).

**What the switch does not cover, or covers differently.**

- **Realtime and live** (`/v1/realtime…`, `/v1/live`): these routes choose a Codex login without naming a registered
  model, so with a Codex login they are served whatever the switch says.
- **A plugin executor reached through a plugin's model router, for one of your virtual models**: the plugin decides what
  it runs. For a model that is not a virtual model no router is asked on the request routes, and the request is refused
  with the setting's message, as is a router's rewrite to a provider or to another model that is not a virtual model.
  Alpha search (`/v1/alpha/search`) asks its router first, as CLIProxyAPI does, and then checks both the requested name
  and the router's choice: the router sees the name, nothing is served under it.
- **The Gemini format** (`GET /v1beta/models`) names a model by the name it shows a Gemini client (a plugin executor's
  provider-native name; for an alias spelled `models/gemini-2.5-pro`, the resource `models/gemini-2.5-pro`, which a
  Gemini client generates as `gemini-2.5-pro`). When that name is not a virtual model, the Gemini list leaves the model
  out and its detail answers 404, as its generation is refused; the other formats list the name you kept.
- **A Gemini key whose alias is a full resource name** (`models/gemini-2.5-pro`): keeping the short name
  (`gemini-2.5-pro`) lists the resource and answers its detail, but generation under it is refused, because no account
  registers the short name; CLIProxyAPI routes such an alias the same way with the switch off. Keep the alias's full
  name, or write the alias without `models/`.
- **A plugin that rewrites the final model list** a client receives: what it adds is shown (the switch filters the
  lists the gateway builds, not what a plugin writes over them); a request for it is still refused.
- **The Responses WebSocket** (`GET /v1/responses`): a prewarm (`response.create` with `generate: false`) for a model
  that is not a virtual model is acknowledged by CLIProxyAPI itself (`response.created`, `response.completed`) without
  asking a provider; the generating request is refused, and CLIProxyAPI then closes the socket without the setting's
  message. No model is served and nothing reaches a provider.
- **Speech and video names**: `/v1/audio/speech` and `/v1/tts` turn `tts-1` and the like into `grok-tts`, and
  `/openai/v1/videos` turns `sora-2` into `grok-imagine-video`, before the switch looks at the name. Keep the fixed
  name (`grok-tts`, `grok-imagine-video`); a refusal, and its count, name it too. Fetching a video by id uses
  `grok-imagine-video`, so it is refused while that name is not a virtual model.
- **Claude-shaped model lists** (`GET /v1/models` with `Anthropic-Version`, or Claude Code): CLIProxyAPI shows its own
  generated Claude-like id for each served virtual model and accepts it; it reaches the model behind your virtual model,
  so nothing you did not keep is served through it.
- **An exchange under way when the rule changes** (a stream, a WebSocket session's follow-up on its login) finishes
  under the rule it started with.
- **A request for `auto` already under way when the switch is turned on** is resolved from the virtual models served
  after the save: it may be answered by another of your virtual models than a moment before, or, if none is eligible,
  refused with CLIProxyAPI's own error.
- **A login being replaced by another**: the account count the status shows for a virtual model can be one read behind
  while the replacement happens; the next read is right.
- **A model no account offers**: with the switch on it gets the setting's message instead of CLIProxyAPI's
  unknown-model words, and takes one of the 256 slots of the refusal count. The machine-readable fields are as before:
  HTTP 400, `invalid_request_error`, `model_not_found`, `param: model`.
- **Between a save's answer and its reload** the previous rule is in force; `GET /v8/management/provimux/virtual-models`
  says which.
- **Home mode**: the switch does not apply.
- **CLIProxyAPI's own management views** (the models of an auth file, `registered_models` of
  `GET /provimux/model-lists`) show what each account offers, which with the switch on includes models that are
  refused.

### The right context and output limits for configured models

**What you get.** Models you declare under an API key (Claude, Codex, Gemini, Vertex, xAI, Meta), for example a virtual
model, report the same context window and output limit as the catalog's model they point to.

**Why it matters.** Clients size their conversations and compaction from these numbers. Without the catalog's
values, Codex-format clients fell back to a generic template and Claude-format clients to made-up defaults:

| A virtual model for `claude-opus-5-5` on a Claude API key | Context window | Output limit |
|---|---|---|
| CLIProxyAPI 8.0.77 (Codex-format model list) | 500,000 | none |
| Provimux | 1,000,000 | 128,000 |

**How to turn it on.** Nothing to configure. `max-context-length` on a model still wins.

```yaml
api-keys:
  claude:
    - name: claude-key
      keys:
        - api-key: "sk-ant-..."
      models:
        - name: "claude-opus-5-5"
          alias: "opus"
```

- When several accounts serve one virtual model, the list reports the **smallest** limit among them. `[1m]` variants
  keep their 1M window, and thinking suffixes are ignored when looking the model up.
- When one of them has no known limit, no shared limit is published: the model lists send `null` rather than a
  made-up default.
- OpenAI-compatible entries have no catalog; OpenRouter entries get their limits from
  [OpenRouter built in](#openrouter-built-in).
- When one model name is served by several accounts (rows on logins, keys and OpenRouter), set `display-name` on
  each row that sets it: the list shows the name of the account registered last, so the same name everywhere keeps it
  stable.

### Conversations keep their account across a restart

**What you get.** After a restart or upgrade, conversations go back to the account they were on so the provider can
reuse their prompt cache instead of rebuilding it on another account.

Applies when session affinity is on and the client sends its own session id (Pi, Claude Code, the Codex CLI, or any
client sending a session header or prompt cache key). CLIProxyAPI stores bindings in memory only; without this, a
restart (such as `brew services restart`) sends roughly half of conversations behind a model name with two accounts to
the other account, where the cache is cold.

**On automatically with session affinity.** If `routing.session-affinity: true`, nothing else needs to be set. Check
live status and any block reason with `GET /v8/management/provimux/session-affinity-persist`.

- **First upgrade:** the restart that installs this version restores nothing yet (the prior version wrote no file).
  Snapshot files appear within 5 minutes or at the first stop; restarts after that keep conversations.
- **When it does not apply:** Home mode or `server.kv-store.disabled: true`. Whenever it does not apply for any reason,
  Provimux writes nothing and removes its own earlier files (unless another running Provimux shares the same store).

**How to turn it off.** Set `routing.session-affinity-persist: false` in your configuration, in the console
(**Restarts** page), or via `/v8/management/config/routing/session-affinity-persist`. Provimux writes no snapshot and
removes its own earlier files.

```yaml
routing:
  session-affinity-persist: false
```

**What is written, and where.** Provimux writes an encrypted snapshot beside the KV store every 5 minutes and on stop:
`kv.db.affinity` (encrypted data) and `kv.db.affinity-key` (encryption key). Nothing is read or written during request
routing.

<details><summary>Details: file paths, encryption, contents, and damaged files</summary>

- **Custom store path:** uses `<store-path>.affinity` and `<store-path>.affinity-key`.
- **Encryption & permissions:** `kv.db.affinity` is encrypted with `kv.db.affinity-key`; the snapshot alone reveals
  nothing. On macOS and Linux, the key file is created readable by its owner only, and Provimux checks its owner and
  mode on every use. It does not inspect ACLs or the directory's permissions (that directory already holds login files
  under the same protection).
- **What is inside (readable with both files):** session ids clients sent (including an e-mail address if a client
  sends one as its session id), provider and model names, the hash CLIProxyAPI derived from the opening of a
  conversation without an id, timestamps, Provimux's own fixed sample requests (see upgrade compatibility below), a
  keyed token of each client key's caller scope, and a keyed hash of each account's vendor identity.
- **What is not inside:** no client key (or unsalted caller-scope hash), login file name, login e-mail address, or
  conversation content.
- **File safety & damaged files:** Provimux replaces or removes a file at those two names only when it authenticates
  with that key. Anything else there (including a damaged Provimux file) is left untouched, nothing is restored or
  written, and the state endpoint reports it; remove a damaged snapshot by hand. A file written in full but not yet
  moved into place when the process exited is removed at the next start (unless another running Provimux shares the
  same store); a file cut off midway stays and can be removed by hand.

</details>

**What comes back.** On start, before serving requests, every unexpired binding returns to its previous account with
its remaining lifetime. From there, CLIProxyAPI's normal rules apply as if there had been no restart.

- **TTL cap:** a restored binding never lives longer than its last use plus the currently configured
  `session-affinity-ttl`, and never past its own lifetime.
- **After a crash:** the file stays until replaced by the next write, so routing returns to the last snapshot saved.
  That snapshot is normally at most 5 minutes old (older after a failed write, a second crash before a write, or
  running a version without this feature).

**Which accounts come back.** Every API key comes back, along with logins that carry a stable provider account id
(Claude, Codex, Copilot, Devin, xAI, Vertex service accounts, Meta, and Antigravity). Other accounts start afresh after
a restart.

<details><summary>Details: account markers (a. vs s.), exact id rules, and duplicates</summary>

- **Recognised accounts (`a.` marker):** Provimux must be able to name the account the way its provider does — an
  account whose `accounts[].forecast.account` marker in `GET /v1/models` with header `X-Provimux-Protocol: 3` begins
  with `a.` (see [Which account answered](#which-account-answered); with `models.answered-by: false`, `forecast` is
  `null` so no marker is shown, and the same rule applies). For logins this requires the provider's own id: Claude (an
  organisation id and an account id), Codex (a workspace and a user), Copilot, Devin, xAI, Vertex service account, Meta,
  and Antigravity.
- **Accounts that start afresh (`s.` marker):** Kimi logins, AI Studio connections, logins or keys created by a plugin,
  Claude logins without an organisation id or whose profile Anthropic refused, and any login missing the ids its
  provider's rule reads (see the
  [logins reference](https://github.com/ngvoicu/provimux/blob/main/.github/provimux/logins.md#conversations-kept-across-a-restart)).
- **Status count:** bindings skipped for lack of an identity are reported in `left_out_no_account_identity`.
- **Duplicate credentials:** two credentials that resolve to the same account (same base URL and key under two entries,
  one Vertex service account across two projects, or one Antigravity account across two projects) both start afresh
  after a restart.

</details>

**What does not come back.**

- **Conversations without a session id (when client keys are enabled):** with `access.api-keys` set, CLIProxyAPI
  matches by turns and that matcher is not saved, so these conversations bind afresh. Without client keys, they are
  keyed by a hash of their opening and do come back.
- **Accounts whose identity changed or became unreadable:** bindings require the same vendor account on every 5-second
  check from last use to write. If a login file is replaced by another account's or becomes unreadable while running,
  all its bindings are left out for the rest of the run; a file replaced while stopped restores nothing.
- **Ephemeral routing state:** 429 cooldowns (unless `routing.cooldown.save-cooldown-status: true`), weighted-strategy
  credits, and round-robin position. Devin's per-session request counter resets to 0 (matching Devin's own client
  restart).

<details><summary>Details: upgrade compatibility, client-key scoping, and disk timeouts</summary>

- **Upgrades:** after an upgrade, a conversation returns only when both builds name it the same way. Provimux checks
  this with fixed sample requests and skips mismatches ([design](provimux/design/session-affinity-persist.md)). An
  upstream naming change outside those samples can send a conversation to another account once after an upgrade (cold
  cache; never an error).
- **Client-key scoping:** since CLIProxyAPI 8.1.10, bindings are kept per client key's caller scope (two client keys
  sending the same session id do not share one binding). On restart, bindings are restored only for client keys still
  configured in `access.api-keys`; bindings for removed keys (or scopes from another access provider) are left out and
  counted in `unknown_scopes`. Without client keys, there is no caller scope prefix.
- **Slow or stalled disks:** on an unresponsive disk, the write on stop is aborted after 1.5 seconds and never lands
  later. A start that cannot read the file within 1.5 seconds continues without it, and the state endpoint reports it.

</details>

**A restart in the middle of an answer.** On stop, Provimux saves the snapshot first, then waits for answers in flight
to finish ([Restarts and upgrades](#restarts-and-upgrades)). Active conversations are included because they were bound
when their answer started.

<details><summary>Details: stop timing budget</summary>

- The write takes milliseconds on a healthy disk and times out after 1.5 seconds on an unresponsive one.
- The answer wait (up to `server.restart-drain-seconds`, 25 by default) starts after the write finishes. Neither
  lengthens the other: the write does not wait for answers, and the wait keeps its own length afterwards.
- CLIProxyAPI caps the whole stop at 30 seconds, so with a 30-second wait a 1.5-second stalled write comes out of the
  wait.
- Any change an in-flight answer makes after the snapshot write is not in the file.

</details>

### An overloaded provider does not cost you your first account

**What you get.** When Anthropic or OpenAI briefly refuses a request as overloaded, Provimux waits about a second and
tries the same account once more before falling back. If that second try succeeds, you get the answer with no cooldown
on the account and your conversation stays put.

Without this, a brief refusal (such as Anthropic's `overloaded_error`) pushes the request straight to the next account
by priority — which may cost more or have a shorter cache — and session affinity can keep the conversation there. If
the second try also fails, CLIProxyAPI's `session-affinity-rebind-on` setting decides where the conversation goes next,
just as before.

**On by default.** Nothing to set. To turn it off and keep CLIProxyAPI's own behaviour:

```yaml
routing:
  retry:
    same-account-retry: false
```

**What gets a second try.** Only complete overload error responses from Anthropic's or OpenAI's own API (matching their
documented status code and error field):

| Account | Sent to | The vendor's answer that gets a second try |
|---|---|---|
| Claude (Anthropic API key or subscription login) | `api.anthropic.com` | status 529, 503 or 502, with `"error": {"type": "overloaded_error"}` in the body |
| Codex (OpenAI API key or ChatGPT login) | `api.openai.com` or `chatgpt.com` | status 503, with `"type": "service_unavailable_error"` and `"code": "server_is_overloaded"` in the body |

Nothing else is retried on the same account.

<details><summary>Details: what is never given a second try</summary>

- A Claude or Codex account using another base address (a gateway or compatible service).
- Every other vendor and account type: Gemini, Vertex, AI Studio, Antigravity, Kimi, xAI, Meta, GitHub Copilot, Devin,
  and every OpenAI-compatible entry (OpenRouter included).
- Any 429, and any other status code.
- Any answer mentioning a spend, quota, billing, or rate limit.
- A refusal with header `x-should-retry: false`.
- A refusal matched by one of your `request-scoped-errors` rules (your rule decides, as without this).
- A plain 502, 503, or 504 without the documented overload body.
- A refused, reset, closed, or timed-out connection.
- Anything after the vendor began to answer.
- A request offering the image-generation tool, regardless of how `tool_choice` is written.

</details>

**How long it waits.** Between 0.5 and 1 second by default, and never more than 2 seconds.

- **`Retry-After` absent or 0:** waits 0.5 to 1 second.
- **`Retry-After` of 1 or 2 seconds:** waits that exact duration.
- **`Retry-After` above 2 seconds:** skips the second try and moves on immediately, as without this.
- **Stop or restart during the wait:** lets the second try run and its answer finish within the
  [restart wait](#restarts-and-upgrades).

**At most one second try per request.** Provimux retries at most once per incoming request, across all accounts,
`request-retry` rounds, and refreshes (wait capped at 2 seconds).

CLIProxyAPI handles the second try's response like any other answer, so it can trigger follow-up rounds that would not
have happened without it (for example, 529, then 429 on the second try, then a later round that succeeds).

**What you see.** Each second try logs one line, and `GET /v8/management/provimux/same-account-retry` reports whether
the rule is active and retry counts since startup.

```
same-account retry: status 529 overloaded refusal on provider=claude auth_file=…; called the executor a second time after 812ms: it returned without an error
```

<details><summary>Details: response headers, Savings counts, and status endpoint fields</summary>

- **Headers & session route:** the response carries the answering account's headers (`X-Provimux-Account`; see
  [Which account answered](#which-account-answered)), and a
  [session-route show](#send-a-conversation-back-to-your-first-account) reports that account as bound. Exception: if
  keep-alive comments before the first token are enabled, headers may already be sent before the second try, in which
  case the answer has no account headers.
- **Savings:** counts the refused attempt and the answered attempt as two requests; only the answered one has tokens.
- **Status endpoint (`GET /v8/management/provimux/same-account-retry`):** returns the value in use, whether your config
  explicitly sets it, and counts since startup — second executor calls without error, with error, and times the client
  disconnected during the wait.

</details>

<details><summary>Details: limits</summary>

- **Started responses:** faults arriving after the vendor begins answering are never retried, including an "Overloaded"
  event inside an already-started stream (even as the first event). You receive it as before.
- **Creation requests:** requests that create output when sent are never sent twice — images (and any request offering
  the image tool), videos, speech, and Gemini interactions.
- **WebSocket:** a WebSocket turn is never sent twice.
- **Home mode:** a gateway connected to CLIProxyAPI Home does not retry (Home chooses accounts).
- **Token counting:** `count_tokens` requests are not retried.

</details>

### Send a conversation back to your first account

**What you get.** A client can check which account its conversation is bound to and release that binding so the next
message returns to the first free account. To do this automatically after a quiet period, see
[A conversation that fell back goes back by itself](#a-conversation-that-fell-back-goes-back-by-itself).

When an account cools down, routing moves the conversation to the next account serving that model name. With
`routing.session-affinity: true`, it stays there even after the first account recovers — which can mean a shorter
prompt cache or higher price.

**How to use it.** Call either endpoint with your client key (`access.api-keys`), just like a model request (a gateway
without client keys returns `not-seen`):

- **Show (`POST /v1/provimux/session-route`):** returns the bound account for a model name, read-only. Also reports
  since when it was bound, which account it fell back from, the accounts currently first in line, whether a
  higher-priority account is free, and (if not) when the first is expected free. Safe to call repeatedly: reads current
  gateway state, changes nothing, sends nothing to a vendor, and ends no cooldown.
- **Release (`POST /v1/provimux/session-route/release`):** removes the binding so the next message routes like a new
  conversation, to the first free account it may use. Sends nothing upstream. Pass the `binding` value from Show as
  `expect` to release only that exact binding: the token stays unchanged across messages, changes whenever a binding is
  removed and recreated (even on the same account), and a stale token returns `409` with the current state and new
  token without releasing anything.

```bash
PROVIMUX=http://127.0.0.1:8317   # on the same machine; from another machine, use the server's address
curl -s "$PROVIMUX/v1/provimux/session-route" -H "Authorization: Bearer $KEY" \
  -H 'X-Session-Affinity: <session id>' -d '{"model":"opus"}'
curl -s "$PROVIMUX/v1/provimux/session-route/release" -H "Authorization: Bearer $KEY" \
  -H 'X-Session-Affinity: <session id>' -d '{"model":"opus","expect":"<binding>"}'
```

Using a Codex WebSocket? Close the connection **before the next message** after a release (see details below).

<details><summary>Details: matching rules, account shape, WebSockets, and sub-agents</summary>

- **Identify the conversation the same way its messages do:** send the same session header (`X-Session-Affinity`,
  `Session-Id`, `X-Claude-Code-Session-Id`, …) or put the body fields under `identity` (for example
  `{"identity":{"prompt_cache_key":"project-a"}}`).
- **Ask under the model name you send:** works for a plain model name, and for `auto` as long as the catalog's first
  model has not changed since. Otherwise — or if a plugin rewrote the name — ask under the routed model (`routed_model`
  from an earlier answer, or the plugin's target).
- **Scoped per client key:** a key sees and releases only conversations the gateway has seen it use since startup
  (after a restart, starting from the conversation's next message). Everything else returns `not-seen` — including
  another key's conversation or one forgotten after expiry. A Show sent the instant a streamed answer finishes can also
  answer as if that message had not been sent yet.
- **Account row shape:** each listed account carries the same route fields as `GET /v1/models` with header
  `X-Provimux-Protocol: 3` (`provider`, `kind`, `priority`, optional `host`, and optional `account` holding the marker
  from `forecast.account`), without the `forecast` wrapper or its `gateway_protocol`, `model`, `answered`, `expected`,
  `adds`, or `billing_mode` fields ([Which account answered](#which-account-answered)). An account no longer listed
  appears only as `{"listed": false}`.
- **Codex WebSocket:** close the connection **before the next message**. A message sent on the open connection binds
  the conversation back to the old account, and closing afterwards does not undo it (release again, then close).
  Responses include `websocket_may_hold: true` when this applies.
- **Message in flight during release:** under the default rebind policy, if an in-flight message finishes by rebinding
  to the same login and then fails because of that login, the gateway drops the new binding too and the next message
  picks again. With `session-affinity-rebind-on: never`, the new binding stays.
- **Sub-agents:** each sub-agent keeps its own binding. With sub-agent inheritance on (the default), a released
  sub-agent's next message goes back to its parent's account even if Show named a higher one, and a sub-agent started
  after a release follows its parent's current binding. With inheritance off, a new sub-agent routes on its own.
- **When affinity is inactive:** with `routing.session-affinity: false`, in Home mode, or under a plugin scheduler,
  nothing is bound or kept; both endpoints report why in `affinity`.

</details>

<details><summary>Details: known limits</summary>

- **Release without `expect`:** called at the exact instant the gateway forgets your key, it can remove a binding now
  used by another key's conversation of the same name. Pass `expect` to prevent this.
- **Colons in ids or names:** session ids or model names starting or ending with a colon (`:`) can make two
  conversations collide so they are shown or released together.
- **Rare `expect` responses:** (1) after the binding table fills (65,536 conversations) and the same account is bound
  again, an old `expect` still matches; (2) after a binding expires and a Show arrives before it is bound again on the
  same account, Release returns `409`. Call Show again and use the new token.
- **Suspended models:** if every registration of a model is suspended, the model list shows no account for it, but Show
  still names the bound account and Release names it in `was`.
- **Reloads and scheduler changes:** right after a config reload or adding/removing a plugin scheduler, a conversation
  may show `not-seen` until its next message after a Show. One turned off just as a message ended may show `not-bound`
  once turned back on, until its binding lifetime passes (`session-affinity-ttl`, 1 hour by default).

</details>

### A conversation that fell back goes back by itself

**What you get.** Set a quiet time once, and a conversation that fell back returns automatically on its next message —
to the highest-priority account that message may use — once no message has been routed to an account for that long.

Without this, session affinity keeps a fallen-back conversation on the lower-priority key (which may have a shorter
prompt cache or higher price) even after the first account finishes cooling down.

```yaml
routing:
  session-affinity: true
  session-affinity-return:
    cold-after: "6m"
```

**How to pick the time.** Set `cold-after` to the longest prompt-cache lifetime of any account a conversation can fall
back to, plus a margin (providers refresh the cache when a request reads it). Provimux never moves a conversation that
had a message routed to an account within `cold-after`.

Two things do not count as use: a message refused before choosing an account (it reached no provider), and time spent
streaming an answer (so the message after an answer taking longer than `cold-after` can return).

**Duration rules.** Use a duration of at least `1m` (`"6m"`, `"1h30m"`), shorter than `session-affinity-ttl`. Off by
default (omit the key or set `cold-after: null`).

<details><summary>Details: how it decides, what is left alone, status endpoint, and limits</summary>

- **When it decides:** only on the conversation's own next message, and only if the bound account is below the
  highest-priority account that message may use right now (including after you add a higher-priority account). It drops
  the binding and routes the message like a new conversation. In any doubt it does nothing. Sends nothing to any
  provider and changes no account's state.
- **Validation & updates:** any value shorter than `1m` or invalid is refused with the key named; a config API write
  leaves the file unchanged. At or above `session-affinity-ttl` it does nothing because an unused binding expires
  first. Changes apply from the next message; each conversation's first message after a change is not judged.
- **Left alone:** sub-agents and forks (they follow their parent), conversations without a client session id, messages
  pinned to one account (such as a follow-up on an open Codex WebSocket), and a conversation's first message after a
  restart. Also inactive when session affinity is off, in Home mode, with a plugin scheduler, or with
  `session-affinity-rebind-on: never`.
- **Seeing it:** `GET /v8/management/provimux/session-return` (management key) reports whether it is in effect and, if
  not, why (`not-set`, `not-below-ttl` with the `ttl_s` compared against, `rebind-never`, `session-affinity-off`,
  `home-mode`, or `plugin-scheduler`), plus how many conversations were sent back since startup (one conversation can
  count more than once). A client's `POST /v1/provimux/session-route` reports whether it is in effect and the time in
  its `rule` field.
- **Known limit:** after a scheduling plugin is switched off while the gateway runs, a conversation it routed in the
  meantime can return on its first message.

</details>

### Codex WebSocket: a full replay stays a replay

**What you get.** On the `/v1/responses` WebSocket, a client that sends its whole conversation again (without
`previous_response_id`) gets that conversation answered, not a merged one.

**Why it matters.** CLIProxyAPI treats such a request as an addition to the previous turn unless it contains
assistant or tool items. A client that re-sends its first request unchanged, for example to keep the prompt cache
warm, had it merged: previous input, previous output, then the same input again. The model saw the conversation
twice and the request was billed at about twice the input.

**How to turn it on.** Always on. A request with no `previous_response_id`, the same `model` as the previous request,
and an input that starts with every input item of the previous request, in order, replaces the transcript. An
incremental request that names no model still appends, and pending tool calls answered by a replay are kept.

### Model routes and live-list status for the console

**What you get.** Read-only management endpoints that the Provimux console,
[provimux-ui](https://github.com/ngvoicu/provimux-ui), uses for its own pages: for each
model, every login and key that registered it with the cooldown recorded on it; and for each login, which list
decides its models and the state of its live model list.

**Why it matters.** The model list for clients names no account by design. The operator needs to see which logins
and keys carry a model, which of them have a cooldown recorded and until when, and whether a login's live list is
current or failing, without reading the log.

**How to use it.** Nothing to turn on. They take the management key, like every `/v8/management` route.

- `GET /v8/management/provimux/model-routes`: per model, its routes in priority order, each with `provider`, `kind`
  (`oauth` or `apikey`), `priority`, the `host` of an API key, the login named as the credentials page names it
  (`name`, `email`, `label`, only for logins that page lists; otherwise `auth_index` identifies it), its limits and
  reasoning levels, and a `recorded_cooldown` (for the credential or for one model, until when, and a reason code).
  `?model=<id>` (repeatable) narrows the list. While [`models.only-virtual-models`](#serve-only-virtual-models) applies,
  it lists only the models it serves.
- `GET /v8/management/provimux/model-lists`: the `readings` catalog status (`state`, `dataset_version`, `generated_at`,
  `fetched_at`, `from_cache`, `last_failure`), and per login, the `source` that decides its models (`live`, `published`,
  `built-in` or `none`), its live list (`held`, `expired` after 7 days, `fetched_at`, `from_cache`, how many models
  it listed, the last failed fetch as a category with the provider's HTTP status), how many models it serves and how
  many of them the catalog doesn't have yet. `?auth_index=<index>` adds that login's models with the source of each
  value; `?view=live` adds each login's list as the provider returned it. A `keys` array has a row per API key whose
  list refreshes itself or could: whether its service is asked (`key.not_asked`: `fixed`, `live_lists_off`,
  `no_list_endpoint`), when its list was refreshed and the last failure, the ids it learned (`key.learned`), and its
  rows the service no longer lists (`key.unlisted`); with `?auth_index=` every model it serves, `learned` or a row,
  and whether the service lists it (`listed`).
- `GET /v8/management/provimux/virtual-models`: the state of [`models.only-virtual-models`](#serve-only-virtual-models):
  the switch, your virtual models with who set each (`alias` or `keep`), how many accounts serve each and the ids served
  through it (its copies under an account's prefix, its spellings with a thinking suffix), the `keep` entries it
  ignores, every other name an account offers with those accounts, the names refused since the switch went on, and
  `applied` (the ETag and generation of the config whose rule is in force). Every registered name is in exactly one of
  your virtual models and the others, judged as a request for it would be; each answer is built from one rule.
- They report what Provimux has recorded. They do not predict the router: they don't say which route a request
  would get, whether a route is selectable right now, which route answered last, or when a list is fetched next.
- No response carries an API key, a token, an auth ID, a base URL beyond its host, or any provider error text. Stock
  CLIProxyAPI answers 404 on these paths.

The contract is [`openapi.yaml`](provimux/design/pui13/openapi.yaml), with example responses next to it.

```bash
curl -s "$PROVIMUX/v8/management/provimux/model-routes" -H "Authorization: Bearer $MANAGEMENT_KEY"
```

### Works with Pi

Provimux works with any client CLIProxyAPI works with. For [Pi](https://pi.dev), two extensions read what
[which account serves each model](#which-account-serves-each-model-and-which-one-answered) reports:

- [pi-provimux](https://github.com/ngvoicu/pi-provimux) adds Provimux (or CLIProxyAPI) as a Pi provider, `provimux`.
  Each model's name ends with the keys that serve it, then what it falls back to: `Anthropic api, fallback
  OpenRouter api` (`api` is an API key). Pi 1.6.0 or newer shows the name on every line of
  `/model`, after the id. After each answer, its footer names the service that answered (`answered: OpenRouter api`),
  and it hands that model's price and cache lifetimes on to pi-cache-keeper.
- [pi-cache-keeper](https://github.com/ngvoicu/pi-cache-keeper) keeps the prompt cache warm and compacts from it. Its
  footer shows the kind of account that answered last.

![Pi's /model list with Provimux. Each line shows the model id, its name with where it comes from in parentheses, and [provimux]: "claude-opus-5-5 (Claude Opus 5.5 · Anthropic sub, fallback api)", selected and current; "gpt-6.2-sol (GPT-6.2-Sol · OpenAI sub, fallback api)"; "gpt-6.2-astra (GPT-6.2-Astra · OpenAI sub, fallback api)"; "gpt-6.1-terra (GPT 6.1 Terra · OpenAI sub, fallback api)"; "gpt-6.1-sol (gpt-6.1-sol · OpenAI api)"; "devin/gpt-6-astra (GPT-6 Astra (Devin) · Devin sub)"; "gpt-6-astra (gpt-6-astra · OpenAI api)"; "gpt-6-luna (gpt-6-luna · OpenAI api)"; "devin/gpt-6-luna (GPT-6 Luna (Devin) · Devin sub)"; "aion-labs/aion-2.0 (aion-labs/aion-2.0 · OpenRouter api)". Below the list: "(1/1064)".](provimux/media/pi.png)

```bash
pi install npm:pi-provimux
pi install npm:pi-cache-keeper
```

Their READMEs describe the settings.

## Subscription logins

Provimux can also use a subscription login you own; whether a provider allows that is set by its terms, and you are
responsible for following them.

<a id="live-model-lists-for-each-login"></a><a id="devin-real-output-limits-and-a-quota-pause-per-model"></a>
Reference: [Logins](https://github.com/ngvoicu/provimux/blob/main/.github/provimux/logins.md).

## Known issues

**Thinking levels on Codex WebSockets.** When Sign in with ChatGPT or a model that cannot accept
`configuration_update` items requires Provimux to send the thinking level as a request parameter, Provimux
carries that level to later creates and appends that continue the answer.

- Provimux keeps the records for the lifetime of the upstream socket.
- A parent outside the latest 16 answers, or answered on a different socket, uses the request as before.
- A steering update takes effect on the next explicit continuation. It cannot change the level of a response
  the provider starts on its own.

## Requests to providers

The requests Provimux sends to providers are the same as CLIProxyAPI's, except where a feature above says otherwise:

- for OpenRouter entries: the cache markers, the cache lifetime in explicit mode, and the `X-Session-Id` header;
  Provimux also reads OpenRouter's public model list;
- on OpenAI API keys: a client's `prompt_cache_options.ttl`;
- on Codex API keys: the client's own `User-Agent` and `Originator`, not Codex's (CLIProxyAPI sends Codex's unless
  `disable-codex-cloaking` is set, and OpenAI refuses that on some organizations); a key whose own entry says
  `disable-codex-cloaking: false` is still cloaked, and so are Codex logins. Known limit: `/v1/alpha/search` on a Codex
  API key (`alpha-search: true`) still sends Codex's `Originator: codex_cli_rs`;
- on the Codex WebSocket: the transcript of a full replay;
- for Devin: the output limit of each model, when the real limits are in use;
- unless `models.live-lists: false`: each Claude, Codex, Meta and Devin login, and each Gemini API key on Google's own
  host, asks its provider for its model list (at startup and every 3 hours);
- unless `models.live-lists: false`, or the key says `fixed-models: true`: each API key with its own models list asks
  its service for its model list (at startup, every 3 hours and when the key is added or changed), at the host you
  configured for that key (Meta's own for a Meta key without one), with that key, its headers and its proxy: the
  request the console's "Get the list from …" button sends (`<base-url>/models` for an `openai-compatibility` key,
  once more without the key and headers after a 401 or 403; `/v1/models` for Claude, Codex, xAI and Meta keys;
  `/v1beta/models` for a Gemini key on its own host).

CLIProxyAPI itself, and so Provimux, also sends two requests from its start, whether or not you have an xAI or an
Antigravity account, that go to neither a model provider nor providers.dev:

- the Grok CLI version check: `GET https://registry.npmjs.org/@xai-official/grok/latest`, at startup and every 3
  hours, through your configured proxy; xAI requests then carry that Grok CLI version;
- the Antigravity version updater: `GET` of the latest-release manifest of Google's Antigravity updater
  (`https://antigravity-hub-auto-updater-974169037036.us-central1.run.app/manifest/latest-arm64-mac.yml`), at startup
  and every 3 hours, through your configured proxy; Antigravity requests then carry that client version.

Provimux also refreshes its providers.dev readings catalog unless `models.published-lists: false` (and never in home
mode): at startup, every 6 hours and on `POST /v8/management/models/refresh`, it checks
`GET https://providers.dev/api/v3/meta` and fetches the published provider readings snapshots
(`GET https://providers.dev/api/v3/readings/{provider}`) for the fixed list of providers, through your configured proxy,
with `User-Agent: provimux/<version>` and conditional `ETag` headers. Nothing about your keys, accounts, models or
requests is sent. providers.dev sees what any web server sees, the address the request comes from. The verified snapshot
is kept in `readings/current.json`, so a start without network has the readings of the last run, and serves
model limits, gap-filling values and Savings prices from one catalog. A dataset dated more than 24 hours ahead of the
gateway's clock is refused.

## Support

Provimux is free and stays open source (MIT). For companies that run it, providers.dev offers support plans:
**Community** (free: [GitHub issues](https://github.com/ngvoicu/provimux/issues), best effort) and **Team**, **Business** and **Priority** (paid),
listed with prices and terms at
[provimux.providers.dev/support](https://provimux.providers.dev/support/). A paid plan buys a private channel and a
first reply within a stated number of business days: a reply, not a promised fix. Provimux has one
maintainer, and we say so: announced holidays pause the clock, there is no 24/7 and no uptime promise for a service
you host yourself, and the code stays MIT, so you can always fork it.

## Built on CLIProxyAPI

Provimux is built on [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) by
[Router-For.ME](https://github.com/router-for-me), started by [Luis Pater](https://github.com/luispater). Nearly
everything Provimux does is CLIProxyAPI's work: the logins, the providers, the translation between formats and the
routing. Its console, provimux-ui, is the
[CLI Proxy API Management Center](https://github.com/router-for-me/Cli-Proxy-API-Management-Center), also by
router-for-me. Provimux adds the features above on top of each CLIProxyAPI release.

This repository's GitHub **Sponsor** button goes to [the owner's GitHub Sponsors](https://github.com/sponsors/ngvoicu).
Sponsorships support Provimux and the owner's other open-source tools.
Setup and workshops for teams, with or without Provimux: [ngvoicu.dev/consulting](https://ngvoicu.dev/consulting/).

## License

MIT, like CLIProxyAPI. See [LICENSE](../LICENSE).

Provimux is not affiliated with or endorsed by Anthropic or OpenAI.
