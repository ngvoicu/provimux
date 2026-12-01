# Changelog

Provimux's own changes, newest first. Each release's notes on
[GitHub Releases](https://github.com/ngvoicu/provimux/releases) also list the CLIProxyAPI release it is built on.
To upgrade a Homebrew install: `brew update && brew upgrade ngvoicu/tap/provimux`, then
`brew services restart provimux`.

## Unreleased

**An empty client-key list shuts everyone out; the config and logins are readable by their owner only; a new
install's first start ends with a request that works.**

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
