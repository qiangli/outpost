# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

**`bashy sprint` is the source of requests, plans and details for every agent** — every todo is tracked and accounted for as a STORY in a sprint: read the sprint card (spec-ref, acceptance, continuity) for what to do, and never pick up a todo without a story in a `bashy sprint` (file one first). Delivery commits carry `Sprint:` / `Story:` / `Story-ID:` trailers.

## Overview

`outpost` is the home-host agent for the cloud portal at `ai.dhnt.io` (the **cloudbox** service). One binary runs on each machine the user wants to surface through the portal: it `register`s once with a one-time code, then `start` dials back through the matrix tunnel and serves local apps (HTTP reverse-proxy, PTY shell, VNC desktop, clipboard, /auth) so portal users can reach them at `https://ai.dhnt.io/matrix/h/<host>/app/<name>/`.

The local HTTP server binds loopback only — the cloud reaches it strictly through the matrix tunnel.

## Common commands

Requires Go 1.25+ (see `go.mod`). `go.mod` pins its siblings at real versions: coreutils and yoke as requires at pseudo-versions, and the forks as versioned replaces (`mvdan.cc/sh/v3 => github.com/qiangli/sh/v3`, plus readline, filebrowser, gotreesitter and goawk) — the shell runner depends on the sh fork. The sh fork additionally implements `disown` / `kill` / `nohup` / `setsid` as builtins (upstream has them only as declarations or not at all), which is what lets `nohup ... &` survive a closed SSH session in the matrix shell. The fork also ships `mvdan.cc/sh/v3/interactive` — a reusable read-edit-execute loop wrapping `ergochat/readline` around `interp.Runner`, originally extracted from `cmd/bashy`; this is what gives the matrix shell + `/ssh` arrow-key history, cursor editing, and Ctrl-R reverse search that upstream `parser.Interactive` does not provide.

A standalone clone builds with stock go (it downloads the pins); inside the dhnt umbrella the root go.work builds the live sibling submodules. The pre-push hook checks the standalone graph (`GOWORK=off go list -deps`). Move pins with `bashy mod sync` (rules: the dhnt umbrella's `docs/bashy-go-module-contract.md`).

```bash
# Build scripts (Makefile delegates to these canonical scripts)
./scripts/build.sh           # → ./bin/outpost
./scripts/build-all.sh       # cross-compile darwin/linux/windows × amd64/arm64
./scripts/install-bin.sh     # build + install to $DHNT_BIN_DIR (default ~/.local/bin)
./scripts/tidy.sh            # go mod tidy + go fmt ./... + go vet ./...
./scripts/clean.sh           # rm -rf ./bin

# Rebuild outpost from outpost (zero system-git, zero make — only Go toolchain required):
outpost git clone https://github.com/qiangli/outpost.git
cd outpost
outpost shell ./scripts/build.sh
# → ./bin/outpost

# Tests (no test wrapper script). Test files live under:
#   internal/agent/{auth,apps,clipboard,ssh,hostkey,tunnel,outbound}_test.go
#   internal/agent/portal/exchange_test.go
#   internal/agent/conf/{file,url}_test.go
#   internal/agent/admincore/{networking,services}_test.go
#   internal/agent/svcunit/{svcunit,store}_test.go   — unit exposure + providers
#   internal/agent/adminui/{adminui,e2e,suggestions,builtins,services,cluster,login_limiter}_test.go
#   internal/agent/mcpapi/mcpapi_test.go        — end-to-end MCP protocol roundtrip
#   cmd/outpost/docs_test.go                    — drift detector for embedded docs
# -tags fb_archives is what outpost ships (GO_TAGS in scripts/lib.sh): the
# files builtin's folder download offers nine formats, six of which the
# ../filebrowser fork keeps behind that tag. A bare `go test ./...` builds
# WITHOUT it and fails TestFolderDownloadFormatCoverage by design — the tag
# is otherwise silent when it goes missing. `make test` passes it for you.
make test
go test -tags fb_archives ./internal/agent -run TestAuth
go test -tags fb_archives ./internal/agent/adminui -run TestE2E
go test -tags fb_archives ./internal/agent/mcpapi   # initialize → list tools → call

# Run from source
go run ./cmd/outpost register --server https://ai.dhnt.io --code <code> --name <host>
go run ./cmd/outpost start
go run ./cmd/outpost stop
go run ./cmd/outpost status                # paired-yet + builtins + apps + outbound
go run ./cmd/outpost services              # service units: declared, wanted, monitor state, published
go run ./cmd/outpost docs settings         # embedded reference (every persisted setting)

# MCP-backed CLI subcommands (drive the running daemon via /mcp/*):
go run ./cmd/outpost apps {list,add,rm,rotate-token,suggest}
go run ./cmd/outpost builtins {show,set --ssh=on/off …}
go run ./cmd/outpost config {show,set --admin-addr 0.0.0.0:17777 …}
go run ./cmd/outpost outbound {list,add,connect,disconnect,rm,suggest}
go run ./cmd/outpost cluster {kubeconfig,userkubeconfig,set,clear,init}
go run ./cmd/outpost mcp {endpoint,rotate-token}
go run ./cmd/outpost pool status           # local LLM-pool participation snapshot
go run ./cmd/outpost depart                # tell cloudbox we're going offline (clean shutdown)
go run ./cmd/outpost kubectl -- get nodes  # auto-fetches a per-user kubeconfig, then execs kubectl
go run ./cmd/outpost upgrade [--local PATH | --from URL | --direct]   # operator-driven self-upgrade (--direct = latest GitHub release)
go run ./cmd/outpost rollback              # swap <binary>.previous back over the live binary
go run ./cmd/outpost remote {login,logout,list} <name>     # cached creds for LAN deploy targets
go run ./cmd/outpost {jobs,fg <pid>,bg <pid>,kill <pid> [SIG]}  # manage matrix-shell detached jobs
go run ./cmd/outpost run -- <cmd> [args...]                # submit as per-user launchd agent (macOS)
go run ./cmd/outpost shell [-c "cmd"]                      # local in-process bash (same engine as matrix shell)
go run ./cmd/outpost {restart,unpair}

# Embedded git client (no system git required — Windows-friendly):
go run ./cmd/outpost git clone https://github.com/qiangli/outpost
go run ./cmd/outpost git {status,log,diff,branch,show,remote,fetch,pull}
go run ./cmd/outpost git {add,commit,checkout,push,init}
go run ./cmd/outpost git {merge,merge-base,rev-list,config,tag,reset,rm,ls-files,blame,grep}

# Companion binaries (separate build targets, separate concerns):
go run ./cmd/outpost-vk -kubeconfig ~/.kube/config -node <name>  # standalone virtual-kubelet PoC (vknode)
# Phase-3 CNI plugin (kubelet exec, not a daemon) — source lives at
# internal/agent/runtime/image/cni/ and is compiled inside the runtime
# container by the multi-stage Dockerfile. No standalone build target.
outpost cluster build-runtime                                    # rebuild the runtime container image from embedded sources

# Client-side helpers (target a paired host from a different machine):
go run ./cmd/outpost connect <host>        # mirrors the web "Connect" button (caches matrix_elev cookie)
go run ./cmd/outpost ssh-proxy <host>      # SSH ProxyCommand (used by ~/.ssh/config stanzas)
go run ./cmd/outpost ssh-config            # emit ~/.ssh/config stanzas for visible hosts
go run ./cmd/outpost ssh <host> [cmd...]   # drop-in ssh; LAN-direct when possible, cloudbox fallback
go run ./cmd/outpost ssh {list,add,show,rm,exec,tunnel,sftp,ls,get,put}  # SSH target tree
go run ./cmd/outpost sshd [--addr :2222]   # standalone LAN SSH server (drop-in sshd; no daemon/pairing/cloudbox needed)
go run ./cmd/outpost scp [user@]host:src dst         # SFTP-backed copy
go run ./cmd/outpost scp --safe [--keep-previous] src host:dst  # amfid-safe binary delivery (atomic posix-rename)
go run ./cmd/outpost shasum [user@]host:path         # sha256 of a remote file (shasum -a 256 format)
go run ./cmd/outpost reach [user@]host               # lan|cloudbox|offline classifier (exit 0|10|20)

# Discovery + peer-assisted repair (Wave 3A):
go run ./cmd/outpost scan                            # mDNS browse for outposts on the LAN
go run ./cmd/outpost peers {list,route-to,history,predicted,help-mint-invite --yes}
go run ./cmd/outpost repair {cloudbox-url,binary,register,remote-binary}  # recover from a broken peer
go run ./cmd/outpost version                         # build provenance (commit, dirty flag, Go version)
```

`outpost start` no longer requires `register` first — on an unpaired host it brings up the admin UI and waits. `register` still exists for installer scripts and for users who want the whole pairing in one CLI invocation; `register --yes` (or answering "yes" to the prompt) re-execs the binary as a detached background process — see `cmd/outpost/main.go:execSelfStart` and `detach_unix.go` / `detach_windows.go`.

## Architecture

### Process layout

`cmd/outpost/main.go` wires a sprawling CLI surface (see "Common commands" above). `start` always launches the **admin / agent-tool loopback listener** (default `127.0.0.1:17777`, override via `$OUTPOST_ADMIN_ADDR` or `--admin-addr`). The listener hosts three things on disjoint path prefixes:

```
127.0.0.1:17777
├── /                  SPA (humans, session-cookie auth)
├── /api/*             admin REST API (humans, session-cookie auth)
├── /mcp/*             MCP streamable HTTP server (agents, bearer-token auth)
├── /_periscope/*      per-app provisioning relay (per-app bearer)
└── /healthz
```

The listener is *never* advertised through the matrix tunnel — it is local-machine only. Two auth schemes coexist by path-prefix isolation (the session-cookie middleware is mounted only on the `/api/*` group; the bearer middleware lives inside `mcpapi.Server.bearerAuth` wrapping `/mcp/*`). They cannot leak into each other.

After the listener is up `start` looks at the merged config:

- **Unconfigured** (`AgentName == ""`): print the admin URL and MCP endpoint without credentials, block on signal/restart. No matrix tunnel, no main loopback server. The user opens the admin URL (or uses MCP / CLI / `outpost register`) to pair; the operation triggers a self-restart.
- **Configured**: continue as before — bind a random loopback port for the main `gin.Engine` (`agent.RegisterRoutes`), build an embedded matrix-tunnel client (`agent.NewTunnel`) and dial `cfg.ServerAddr:ServerPort` with one TCP proxy pointing at the loopback port. All three (admin listener, main server, matrix tunnel) run in the same `errgroup`; cancelling the context shuts them all down.

`start` refuses to boot if another outpost owns the pidfile at `<UserCacheDir>/outpost/outpost.pid` (the matrix-tunnel `RemotePort` is fixed, so two instances would fight over the same slot). `stop` reads that pidfile, SIGTERMs, then SIGKILLs after 5 s.

### Self-restart for tunnel/identity changes

The matrix tunnel is immutable after `NewTunnel`, and the built-in routes (`/shell`, `/desktop`, `/clipboard`) are mounted conditionally at boot. So any save that changes pairing, server URL, agent name, networking binds, or a built-in toggle triggers a binary self-restart — regardless of which surface (SPA / MCP / CLI) initiated it. The flow:

1. Surface handler (`adminui.handleX` / MCP tool / CLI subcommand) calls into `admincore.Server.X(...)`.
2. `admincore` writes the new config (`conf.SaveFile`), mutates live state where applicable, and calls `Server.ScheduleRestart()` — a 1-s debounced timer that collapses rapid toggle flips into a single restart.
3. After the debounce fires, the `restartFn` closure threaded from `main.go` runs: it cancels the errgroup context (so all listeners drain).
4. `g.Wait()` returns; the parent clears the pidfile (so the child can claim it), `execSelfStart`s a detached child, and exits.
5. The deferred `removePidFile` becomes a no-op via an `atomic.Bool` flag — without that, the parent would race-delete the child's freshly-written pidfile.

Custom-app add/edit/remove do *not* restart — `AppRegistry` is concurrency-safe, so the live registry is mutated in place. Outbound mount add/remove/connect/disconnect also stays live (it only touches `OutboundManager`). Restart triggers are: pairing/identity changes, server URL, any built-in toggle (`/shell`, `/desktop`, `/clipboard`, `/ssh`, `sftp` subsystem, plus the podman/ollama built-in proxy apps — those last two register into `AppRegistry` from boot), networking binds (`local_addr` / `vnc_addr` / `admin_addr`), and the `admin_users` allowlist (read once at boot into `AdminSet`).

### Config layering

`internal/agent/conf/`:

- `conf.Load()` reads env vars (`AGENT_*`, `MATRIX_*` — including `AGENT_ADDR`, `AGENT_VNC_ADDR`, `OUTPOST_ADMIN_ADDR`, `MATRIX_SERVER_ADDR`, `MATRIX_SERVER_PORT`, `MATRIX_TOKEN`, `MATRIX_PROTOCOL`, `MATRIX_REMOTE_PORT`, `MATRIX_APPS`, `MATRIX_ADMIN_USERS`, `MATRIX_AUTH_URL`). It deliberately does NOT apply hardcoded defaults — that would mask file lookups. Empty env = empty struct field.
- `conf.LoadFile(path)` reads the JSON written by `register` / the admin UI / MCP / CLI (default path: `<UserConfigDir>/matrix/agent.json` — XDG-aware).
- `start` layers in this precedence order: **CLI flag > env var > FileConfig > hardcoded default** (`conf.Default*` constants). Defaults are applied last so an empty env can fall through to the file value. The portal-returned `Protocol`/`Token`/`RemotePort`/`ServerAddr`/`ServerPort` come from the file and win over env when present.
- `FileConfig.Apps` (structured `[]AppConfig`) is the source of truth once it is present — even an empty slice wins over `MATRIX_APPS`. The legacy env path is still consulted when `fc.Apps == nil` (configs written before the admin UI shipped). Built-in toggles use `*bool` so a missing JSON key on an old config defaults to enabled; read via `fc.ShellOn() / DesktopOn() / ClipboardOn()`.
- Beyond pairing + apps + builtins, `FileConfig` now persists: `local_addr`, `vnc_addr`, `admin_addr`, `admin_users` (the env-only `$MATRIX_ADMIN_USERS` predecessor), `ssh_allow_remote_forward`, `ssh_allow_agent_forward`, `ssh_forward_sockets`, `client_only`, `outbound[]`, `cluster.{enabled,api_url,token,ca,node_name}`, plus two daemon-internal secrets: `admin_session_key` (HMAC for SPA cookies) and `mcp_bearer_token` (auth for `/mcp/*`). Auto-generated on first boot via `conf.EnsureAdminSessionKey` / `conf.EnsureMCPBearerToken`.
- See `docs/settings.md` (also reachable via `outpost docs settings`) for the canonical inventory: every persistable field, its file key, CLI flag, UI location, MCP tool, and side-effect class (Restart / Live / Boot-only).

### admincore — shared business-logic layer (`internal/agent/admincore/`)

Every configuration operation outpost exposes converges on `admincore`. The package is protocol-agnostic — no HTTP, no JSON-RPC, no cobra. It owns:

- `Server` struct holding the FileConfig serialization mutex, the restart-debounce timer, and the cached `BuiltinDetector` (podman/ollama probes).
- Mutation methods one-per-domain: `Pair`, `Unpair`, `SetBuiltins`, `UpsertApp` / `DeleteApp` / `RotateProvisioningToken`, `UpsertOutbound` / `DeleteOutbound` / `ConnectOutbound` / `DisconnectOutbound`, `SetKubeconfig` / `ClearKubeconfig`, `SetNetworking`, `ScheduleRestart`.
- Read-only views: `Status`, `SafeView` (redacted FileConfig), `ListApps`, `ListOutbound`, `AppSuggestions`, `OutboundSuggestions`.
- Validation: `ValidateApp`, `ValidateOutbound`, `normalizePathPrefix`, plus a shared `reservedNames` set (`api`, `static`, `healthz`, `index.html`, `app`, `mcp`, `_periscope`) that all three surfaces enforce identically.
- Typed errors: `*APIError{Status, Msg}`; HTTP layers map `Status` to gin codes, MCP maps to `CallToolResult.IsError=true` text content. Plain `error` becomes 500 / JSON-RPC error.

`main.go` constructs ONE `*admincore.Server` and threads it into both `adminui.New` and `mcpapi.New`. The shared instance is what guarantees the SPA / MCP / CLI can't drift: same mutex serializing saves, same restart-debounce timer collapsing rapid flips, same `AppRegistry` / `OutboundManager` for live mutations.

### Admin UI HTTP layer (`internal/agent/adminui/`)

After the admincore extraction, this package is just the human-facing thin shell:
- `server.go` — listener + gin engine + Serve(ctx). Exposes `Engine()` so `cmd/outpost/main.go` can mount the MCP handler on `/mcp/*` of the same engine.
- `handlers.go` — one HTTP handler per `admincore` method. Each one binds JSON, calls the core method, and renders `respondError(c, err)` which uses `admincore.APIError.HTTPStatus()` for status code mapping.
- `mcp.go` — `GET /api/mcp/credentials` and `POST /api/mcp/token/rotate` — the SPA's "Agent tool credentials" surface.
- `sessions.go` — HMAC-signed cookies (1 h TTL, persisted key in `FileConfig.AdminSessionKey`).
- `middleware.go` — `requireSession`. Skips the gate while `AgentName == ""` (no paired identity to protect yet) when the listener is loopback-only; on a LAN bind it's always-on.
- `bearer.go` — same-host console adapter: on a loopback-only listener, a direct loopback peer presenting the live MCP bearer (constant-time) is admitted to `/api/*` as the OS user. Never on a LAN bind, never for the NoRoute app proxy (which also strips it before forwarding), and `denyBearer` keeps credential reveal/rotate routes (MCP token, control-plane token, per-app provisioning-token rotate) interactive-login only; bearer-admitted `GET /api/apps`, `GET /api/config` and the `POST /api/apps` response redact `sso_secret` / `provisioning_token`.
- `login_limiter.go` — per-IP token bucket on `POST /api/login` (default 5 burst / 12 s refill).
- `ui.go` + `ui/index.html` — embedded vanilla-JS SPA via `//go:embed ui`. The Pair tab carries three fieldsets: pairing, MCP credentials (with reveal / copy / rotate), and Advanced settings (networking + admin_users + SSH-advanced toggles + ssh_forward_sockets). Built-in toggle rows render the canonical `agent.json` key as a small monospace `.key-hint` badge next to each label.

### MCP server (`internal/agent/mcpapi/`)

Mounted on the same gin engine at `/mcp/*` using `github.com/modelcontextprotocol/go-sdk` (the official Anthropic SDK; pinned in `go.mod`).

- `server.go` — wraps `mcp.NewStreamableHTTPHandler` with constant-time bearer-token middleware (`bearerAuth`). Token lives in `FileConfig.MCPBearerToken`; the value is in-memory swappable via `Server.Rotate()` so the SPA's "Rotate" button and the `outpost_rotate_mcp_token` tool both update the live state atomically.
- `tools.go` registers Phase-1 parity tools across files `tools_{pair,builtins,networking,apps,outbound,cluster,lifecycle}.go`. Every tool delegates to one `admincore.Server` method.
- `resources.go` — `outpost://status`, `outpost://config`, `outpost://apps`, `outpost://outbound`, `outpost://services`. Read-only JSON snapshots; same shapes adminui's `/api/*` endpoints return.
- `mcpapi_test.go` drives the full protocol end-to-end against an `httptest.Server`: initialize → list tools (asserts every parity tool is registered) → read resource → call tool. Also covers no-header / wrong-scheme / wrong-token / valid-token paths.

Tool naming uses verb-noun (`outpost_upsert_app`, `outpost_delete_outbound`); CLI subcommands use Unix conventions (`apps add`, `outbound rm`). The mismatch is deliberate — the audiences differ — and `docs/settings.md` documents the mapping.

### CLI as MCP client (`cmd/outpost/`)

`outpost apps`, `outpost builtins`, `outpost config`, `outpost outbound suggest`, `outpost cluster set/clear`, `outpost status`, `outpost restart`, `outpost unpair`, `outpost mcp rotate-token` are all thin MCP clients. The shared plumbing is in `cmd/outpost/mcpclient.go`:

- `dialMCP(ctx)` loads `FileConfig.MCPBearerToken` from disk (mode 0600 — same OS user) and opens a `mcp.StreamableClientTransport` against `http://127.0.0.1:17777/mcp` (or `$OUTPOST_ADMIN_ADDR` if set).
- `callTool(ctx, name, args, out)` and `readResource(ctx, uri, out)` wrap the SDK with JSON round-trip into typed Go structs.
- Connection-refused surfaces as "outpost daemon not running — run `outpost start`" rather than a raw net error.

A few subcommands (`apps add`, `apps rm`, plus the legacy `register` flow) accept `--offline` to bypass MCP and mutate the on-disk `FileConfig` directly via a one-shot `admincore.Server`. Useful for installer scripts that provision a host before the daemon is started for the first time.

The pre-MCP `outbound login/logout/list/add/connect/disconnect/rm` family still uses the session-cookie REST path (`adminClient` in `cmd/outpost/outbound.go`); the new `outbound suggest` uses MCP. Both auth shapes coexist.

### Embedded operator docs (`cmd/outpost/embedded_docs/`, `cmd/outpost/docs.go`)

The canonical operator references live in `docs/<topic>.md` and are mirrored byte-for-byte into `cmd/outpost/embedded_docs/<topic>.md` (the `go:embed` directive can't traverse `..` out of the package). `outpost docs [topic]` walks `embedded_docs/` via `//go:embed all:embedded_docs`. Topics are curated in `docsManifest`. `cmd/outpost/docs_test.go` fails the build if the two copies drift — re-sync with `cp docs/<topic>.md cmd/outpost/embedded_docs/<topic>.md`.

Current topics: `settings` (full inventory of every persisted field), `mcp` (setup + tool catalog + `.mcp.json` snippet).

### Routes (`internal/agent/routes.go`)

All mounted at root:
- `GET /healthz`
- `GET /.well-known/http-message-signatures-directory` — the host key's public half as a Web Bot Auth JWK Set (kid = RFC 7638 thumbprint), response signed over `@authority`; also served on every site app mount (`/app/<name>/...`, public like the MCP metadata) so the owner's signed bashy agent has a same-origin `Signature-Agent` URL (`internal/agent/sigdir.go`).
- `GET /apps` — returns `{agent, apps:[AppEntry...], builtins:{shell,desktop,clipboard,ssh,sftp}}`. Each `AppEntry` is `{name, scheme, require_login, index_path}`. The `builtins` map tells cloudbox which built-in routes this outpost actually mounted, so the portal can hide disabled tiles. `sftp` is the per-toggle SFTP-subsystem entry (it's nested under the `/ssh` server but advertised separately so cloudbox can show "scp/sftp supported" independently). Older outposts omit `builtins`; cloudbox treats that as legacy "all on".
- `POST /auth` — credential check (see Auth below)
- `GET /shell` — WebSocket PTY (binary frames = bytes, text frame `{"type":"size",...}` = resize)
- `GET /desktop` — WebSocket ↔ TCP VNC relay (`--vnc-addr`, default `127.0.0.1:5900`). The relay terminates RFB auth itself from the browser's first JSON frame `{user,password}`: Apple ARD (type 30) with an OS user, VNC Authentication (type 2, DES) or None with an empty user — so it fronts macOS Screen Sharing and the Windows/Linux servers alike (`vncauth.go`). Also published to mesh peers as mesh service `desktop` (`cmd/outpost/desktop_wiring.go`: a loopback listener serving `/desktop` ONLY — never the main engine, whose `/shell` has no auth of its own) so a peer's bashy app opens this screen over the direct link.
- `GET|POST /clipboard` — pbpaste/pbcopy bridge (works around RFB clipboard quirks)
- `GET /ssh` — WebSocket wrapped as a `net.Conn` and fed to an in-process `golang.org/x/crypto/ssh` server (see SSH section). Accepts the `sftp` subsystem channel when `FileConfig.SFTPEnabled` (default on); rejects everything else.
- `POST /admin/upgrade` — cloudbox-pushed self-upgrade. Only mounts on paired hosts (the route helper is called from `RegisterRoutes` only when `deps.AccessToken != ""` *and* `deps.MountUpgradeRoute != nil`). Body is `upgrade.Envelope{release_id, url, sha256, commit, min_from?}`. **No bearer at the HTTP layer** — the route trusts the matrix tunnel as the auth boundary, same model `/apps` and `/healthz` already use. The earlier design (Bearer `<fc.Token>`) didn't survive contact with real deployments: prod cloudbox often runs with an empty `MatrixToken` and outposts paired against it had `fc.Token == ""`, so the route never mounted. The trust path now relies on three layers: the main HTTP server binds 127.0.0.1 only (so cloudbox-via-tunnel is the only reachable caller), the `auto_upgrade` toggle is the operator's opt-out, and the sha256 + envelope.commit + Probe checks gate what the worker actually does. The handler dispatches to `upgrade.Worker.Apply` which runs StageFromURL → Probe → hardlink `<binary>.previous` → atomic rename → `ScheduleRestart`, emitting one JSONL line to `<cacheDir>/outpost/upgrade.log` per phase. Status codes: 202 accepted / 200 replay / 409 in_flight / 304 same_commit / 403 disabled / 412 min_from / 400 bad envelope. See `docs/settings.md` ("Cloudbox-pushed upgrade flow") for the wire contract; the cloudbox sender is the only client.
- `Any /app/:name/*p` — `httputil.ReverseProxy` to the URL registered under that name

`GET /apps`' `builtins` map covers `shell|desktop|clipboard|ssh|sftp`; `*bool` toggles in `FileConfig` (`ShellEnabled`, `DesktopEnabled`, `ClipboardEnabled`, `SSHEnabled`, `SFTPEnabled`) default to enabled when absent for backwards-compat with old configs.

### Apps

`AppRegistry` (in `internal/agent/apps.go`) holds `name → *url.URL` plus per-app `httputil.ReverseProxy` instances and per-app `AppMeta{RequireLogin, LANOnlyPaths, IndexPath}`. Concurrency-safe via `sync.RWMutex` — admin handlers `Register`/`Unregister` at runtime without touching the tunnel. `RegisterFromConfig(AppConfig)` is the helper that registers based on `AppConfig.Scheme`:

- `http`/`https` — TCP target built from `Host:Port` (Host defaults to `127.0.0.1`).
- `unix`/`npipe` — socket-backed. The registry stores a synthetic `http://socket` URL and a per-app `http.Transport` whose `DialContext` dials the local socket (`internal/agent/dialer.go` → `internal/agent/localsock`). Here the scheme stays an EXPLICIT operator-set value rather than being inferred from the path, so an app misconfigured `npipe` on a Linux host fails loudly instead of being silently reinterpreted. Lets an outpost front `docker.sock` / `podman.sock` / `\\.\pipe\docker_engine` without a TCP bind. HTTP/1.1 Upgrade and websockets still work because `httputil.ReverseProxy` hijacks the conn through this transport the same way it does for the default one.
- `tcp` — raw TCP target at `Host:Port` (e.g. `127.0.0.1:22` or `127.0.0.1:5432`). The `/app/:name/*p` handler doesn't run the reverse proxy for these; it accepts a WebSocket upgrade and byte-splices to the TCP target via `serveTCPBridge`. Paired with a `tcp`-scheme `OutboundConfig` on a peer outpost (see "Outbound mounts"). HTTP-mode and TCP-mode names are mutually exclusive — re-registering a name under a different scheme automatically clears the old mode.

Disabled entries are skipped so the admin UI can keep them around without proxying. Seeded by `buildAppRegistry` in `main.go` from `fc.Apps` when structured config is present, else from `MATRIX_APPS="name1=url1,name2=url2"`, falling back to `ycode → http://127.0.0.1:8765` when both are absent. Path rewrite uses `singleJoin` to strip `/app/<name>` cleanly. `Entries()` returns `[]AppEntry{Name, Scheme, RequireLogin, IndexPath}` for `GET /apps`.

### Per-app access control (`ProxyTo` gate in `apps.go`)

The legacy `guest|user|admin` tier was replaced by three orthogonal knobs on `AppConfig` (commit fbe403f). `LoadFile` migrates old configs: `role:"guest"` → `RequireLogin=false`, `role:"user"|"admin"` → `RequireLogin=true`. `conf.ValidRole` is gone.

- **`RequireLogin` (bool)** — when true, the proxy refuses requests that came from cloudbox (i.e. carry `X-Forwarded-Prefix`) unless the cloud-identified caller (`X-Periscope-User`, lower-cased) is the host owner or is admitted by the app's host-grant rules (`internal/agent/grants.go`: circles AND (group OR email), any rule matches, empty list = owner only, callers must be active mutual members). `X-Periscope-Role` is no longer consulted. The rules come from the host-grant copy each satellite attachment serves at `GET <endpoint>/api/v1/hosts/self/grants` (`GrantPuller`, every 30 s + at startup, newest revision kept, failed pull keeps the last copy, nothing persisted); until a copy arrives only the paired owner (`cloudbox.owner_email`) passes. Loopback hits (admin UI subpath, local `/app/<name>/*`) bypass the gate entirely — the LAN/loopback boundary is what gates them.
- **`LANOnlyPaths` ([]string)** — segment-anchored prefix list. A request matching one of these is 404'd when `X-Forwarded-Prefix` is present, so kiosk-style endpoints (e.g. `/kiosk`) can be reachable on the LAN but invisible through the cloud surface. `matchSegmentPrefix` makes `/kiosk` match `/kiosk` and `/kiosk/foo` but not `/kiosks-of-truth`.
- **`IndexPath` (string)** — landing sub-path the cloudbox SPA prepends when constructing this tile's URL. Lets two `AppConfig` rows on the same upstream open at different paths ("Class" and "Class Admin" pointing at one app, each with its own tile + Connect button + cookie scope). Outpost itself doesn't rewrite anything; the field is published via `/apps` for the cloud's benefit.

### Admin UI REST surface (mounted under `/api/*` by `adminui`)

All paths take session-cookie auth (or bypass gate when unpaired + loopback). Each is a one-line wrapper into the matching `admincore.Server` method — see "Admin UI HTTP layer" above for the package layout.

- `GET /api/status`, `POST /api/login`, `POST /api/logout`
- `GET /api/config` (Token redacted; presence reported as `has_token`), `POST /api/config/register`, `POST /api/config/builtins`, `POST /api/config/networking`
- `GET|POST /api/apps`, `DELETE /api/apps/:name`, `POST /api/apps/:name/provisioning-token/rotate`, `GET /api/apps/suggestions`
- `GET|POST /api/outbound`, `DELETE /api/outbound/:path`, `POST /api/outbound/:path/connect`, `POST /api/outbound/:path/disconnect`, `GET /api/outbound/suggestions`
- `POST /api/cluster/kubeconfig`, `DELETE /api/cluster/kubeconfig`
- `GET /api/mcp/credentials`, `POST /api/mcp/token/rotate`
- `GET /api/services` — every declared service unit joined with the monitor's state (see "Service units")
- `POST /api/restart`

Outbound endpoints are only registered when `core.Deps().Outbound != nil` (i.e. once paired with an `access_token`). MCP-credential endpoints are only registered when `main.go` threaded `MCPToken` / `RotateMCPToken` closures in (skipped on test paths).

### Portal exchange (`internal/agent/portal/`)

`portal.Exchange(ctx, ExchangeRequest)` is the single definition of the `POST <server>/api/register/exchange` round-trip. Called by both the CLI `register` command and the admin UI's `/api/config/register` handler; keeping it in one place prevents the two callers from drifting on payload or response shape.

**Pair once with cloudbox (`portal/hostpair.go`).** `register` / `outpost_pair` first POST `/api/v1/hosts/pair` (yoke `docs/cloudbox-members-attach-wire.md` §3). The cloudbox master answers `tunnel:false` + a host token; that identity is stored in `FileConfig.Cloudbox` (`cloudbox` in agent.json), NOT the top-level pairing fields, so the ~60 `fc.AccessToken`/`AgentName` gates in `start` see an unpaired host and no tunnel opens. A 404 means a satellite/standalone server and falls through to the legacy `Exchange` — on the CLI after an owner-consent gate (`confirmLegacyOwner` in `cmd/outpost/main.go`): the legacy redemption makes the code's minting account this host's owner, so `register` prints that and takes y/N (interactive) or `--as-owner-node` (required for non-interactive `--code` / `--no-input` runs) BEFORE the code is consumed. Satellite credentials go in the separate `FileConfig.Attachments`. `Unpair` sends `DELETE /api/v1/hosts/self` first (401 = done; other failures keep the identity).

**Attach to one satellite (`portal/satellite.go`, `admincore/satellite.go`, `cmd/outpost/satellite.go`).** `outpost satellite {list,attach,detach}` (MCP `outpost_satellite_*`) use the cloudbox host token: master `POST /api/v1/satellites/:id/attach` → attach token → satellite `POST /api/v1/hosts/attach` → satellite host token + `registration` (exchange tunnel fields), stored as `attachments[0]`. At boot `start` calls `fc.ApplyAttachmentTunnel()`, which overlays that registration onto the top-level pairing fields IN MEMORY so the one tunnel client and every `AccessToken`/`AgentName` gate treat the satellite like a legacy pairing; `conf.SaveFile` strips the overlay, so it never becomes a persisted legacy pairing. A legacy top-level pairing wins; `attach --migrate` replaces it. One attachment (second = 409 `attached_elsewhere`); attach/detach restart.

### matrix tunnel (`internal/agent/tunnel.go`)

Embeds the underlying tunnel-client library (`github.com/fatedier/frp/client`, aliased as `tunnelclient` in the imports) directly — no config file path. Builds proxies via the in-memory `source.ConfigSource`. Important transport details:

- `Protocol` may be `tcp` (default), `websocket`, or `wss`. For `ws`/`wss` it sets `Transport.TLS.Enable=false` (edge already terminates TLS — double-wrap breaks the handshake) and `HeartbeatInterval=30` (Cloudflare reaps idle WS at ~100 s; the tunnel library's default heartbeat is `-1`/disabled, which would kill the control conn). Production via Cloudflare / DO App Platform uses `wss`.
- `LoginFailExit=false` so the agent survives cloud restarts and dials again with the tunnel library's built-in retry.

### Auth (`internal/agent/auth.go`, `internal/agent/hostauth/`)

Two strategies, selected by whether `AuthURL` is set:

- **OS path (`AuthURL == ""`)**: the submitted username MUST refer to the agent's own running OS user — compared via `hostauth.SameUser`, which accepts the exact local form or the bare account name case-insensitively (so `alice` matches Windows' SAM-compatible `MACHINE\alice`; authentication always runs against the canonical form, so the widened match never changes who gets verified); `hostauth.Authenticator` verifies the password via dscl (macOS) / `unix_chkpwd`+`/etc/shadow` (Linux, **cgo-free**) / LogonUserW (Windows). The platform implementations live in `internal/agent/hostauth/hostauth_{darwin,linux,windows}.go` split by build tags. The Linux path is deliberately pure Go (no cgo PAM): release binaries cross-compile with `CGO_ENABLED=0`, so a cgo authenticator would never link — it shells out to the setuid `unix_chkpwd` helper and falls back to reading `/etc/shadow` + verifying the crypt(3) hash (the fallback covers Ubuntu 26.04 / PAM 1.7.0, whose `unix_chkpwd` rejects valid passwords). LDAP/SSSD/AD accounts that aren't in local `/etc/shadow` need `AUTH_URL` mode. Role defaults to `admin` (whoever can prove the OS password owns the box). If `AdminUsers` is non-empty it acts as an allowlist over the cloud-trusted `X-Periscope-User` header; missing entries get downgraded to `user`.
- **AuthURL path**: agent POSTs `{user,password}` to the external endpoint and trusts the returned `{user,role}`. `AdminUsers` is ignored. `--title` is required at register time because no OS user exists to derive a portal subtitle from.

The cloud's `/matrix/h/:host/elevate` is what proxies to `/auth`. The agent never mints session tokens — only the cloud does, because only the cloud has the OAuth-identified caller.

### Shell

`internal/agent/shell.go` glues WebSocket to `internal/agent/shell.Session` (a PTY-wrapped runner from the forked `mvdan.cc/sh/v3`). Three goroutines per connection: PTY→WS, runner, and the foreground WS→PTY loop. The package itself is `internal/agent/shell/` with `runner.go` + `runner_errs.go` + `env.go`, build-tagged `pty_{unix,windows}.go`, and `vpty.go`.

On Windows there is no kernel PTY an *in-process* runner can sit behind (ConPTY attaches a child process; the qiangli/sh interpreter lives in this process), so `openPTY` hands out the **virtual PTY** from `vpty.go`: a pipe-backed master/slave pair that emulates just enough line discipline — ONLCR (`\n`→`\r\n`) on runner output, ICRNL (`\r`→`\n`) on keystrokes, tracked window geometry. The remote terminal (SSH client after pty-req, or xterm.js) is already in raw mode and does the rendering; echo and line editing are readline's own, switched on via the fork-only `interactive.Options.AssumeTTY` (raw-mode enter/exit become no-ops). Two load-bearing details: the input direction is a real `os.Pipe` fd handed to `interp.StdIO` directly — any non-`*os.File` stdin makes interp spawn a copier goroutine that steals keystrokes from readline — and `vpty.go` is deliberately untagged so unix test runs cover the Windows code path (`vpty_test.go`, incl. a full interactive session). Same in-process bash on every platform: the SSH/shell surfaces never fall back to cmd.exe/powershell. Accepted v1 gaps vs. a real PTY: no SIGWINCH (size re-polled per prompt), `tty` reports "not a tty", ^C is a byte not a signal.

`Session.Run` delegates the interactive read-eval loop to **`mvdan.cc/sh/v3/interactive`** (a fork-only package in the sibling at `../sh/interactive/`). That package wraps `ergochat/readline` around `interp.Runner` to give matrix-shell + `/ssh` users arrow-key history navigation, cursor movement, Backspace/Ctrl-W/Ctrl-U/Ctrl-K editing, Ctrl-R reverse search, and history-file persistence. Without it, upstream `parser.Interactive`'s cooked-mode pass-through would deliver `\x1b[A` literally to the lexer on every up-arrow. The non-obvious wiring is `interactive.bindTTY`: `ergochat/readline`'s default raw-mode handler hardcodes `syscall.Stdin` (fd 0), which is wrong for any embedder driving a PTY slave on some other fd. `bindTTY` inspects `Options.Stdin` and, when it's an `*os.File` on a TTY, installs custom `FuncMakeRaw` / `FuncExitRaw` / `FuncIsTerminal` / `FuncGetSize` keyed off that fd. The PTY slave is in raw mode while readline is reading a line, and back to whatever termios the next command sets when running — so curses programs (`vim`, `htop`, `less`) see a real `/dev/ttysNN`.

History persists at `$OUTPOST_SHELL_HISTORY` if set, else `<UserCacheDir>/outpost/shell_history` (created with mode 0700 on first call). Both the browser matrix-shell tab and an SSH session share the same file — they're the same Session.Run code path. In unit tests, the `ptyDrain` helper in `runner_test.go` doubles as a minimal terminal emulator: it answers readline's `\x1b[6n` DSR cursor-position query with `\x1b[1;1R` so the prompt actually renders. Production responders are xterm.js (browser) and the SSH client's local terminal emulator.

`shell.BuildEnv()` (in `env.go`) is what the runner gets via `interp.Env(...)`. It takes the outpost process's env (`os.Environ()`) and **prepends** to PATH: the outpost binary's own dir, `$HOME/bin`, `$HOME/.local/bin`, `/opt/homebrew/{bin,sbin}`, `/usr/local/{bin,sbin}` — dirs that exist and aren't already on PATH. This is load-bearing because launchd-spawned daemons get a very narrow PATH (`/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin:/opt/homebrew/bin` on macOS LaunchDaemons), and the absence of `$HOME/bin` is what caused `which outpost` to return empty inside the matrix shell — turning `ls -la $(which outpost)` into `ls -la` (cwd listing). Same helper is used by `agent/ssh.go`'s `runExecCommand` (the SSH `exec` channel runner) — note that `exec`-channel commands bypass `interactive.Run` entirely; they're one-shot, not interactive.

`shell.CoreutilsExec` (in `coreutils.go`) is an `interp.ExecHandlers` middleware wired into all three runner constructors (interactive Session, `outpost shell` local runner, and `runExecCommand`): when a command name misses PATH but is implemented by the embedded pure-Go registry in `github.com/qiangli/coreutils/cmds/all` (~70 tools — `ls`, `cat`, `head`, `whoami`, `grep`, …), the embedded implementation runs in-process. A real binary on PATH always wins, so unix hosts see no behavior change; the fallback exists for Windows (and minimal containers), where agentic callers previously got 127 for every core tool. Operand/cwd resolution threads through `interp.HandlerCtx` (`tool.RunContext{Dir, Env, Stdio}`) — never the daemon process's globals.

### SSH

Two halves — a server inside the outpost agent and client-side CLI helpers:

- **Server (`internal/agent/ssh.go`)**: `GET /ssh` accepts the WebSocket, wraps it as a `net.Conn`, and hands it to an in-process `golang.org/x/crypto/ssh` server. Trust model mirrors `/shell` and `/desktop`: the submitted SSH username MUST refer to the agent's OS user (rejected pre-PAM otherwise; `hostauth.SameUser` accepts the bare account name against the qualified Windows form, same rule as `/auth`). When cloudbox stamps `X-Periscope-Role: user|admin` on the WSS upgrade — meaning the caller already cleared the `matrix_elev` gate via `/matrix/h/<host>/elevate` — the handler skips the SSH-protocol password challenge to avoid prompting twice for the same OS password. Without that header, the `PasswordCallback` delegates to the same `hostauth.Authenticator` used by `/auth` (PAM / dscl / LogonUserW). The channel dispatcher accepts three channel types: `session` (interactive shell + `exec`, the original use), `direct-tcpip` (stock `ssh -L` / `ssh -D` operator port-forwarding), and `direct-streamlocal@openssh.com` (the OpenSSH extension for unix-socket forwarding — the channel podman's `ssh://` URL transport uses). `direct-tcpip` is gated by `FileConfig.SSHAllowLocalForward` (default on) and by a loopback-only destination allowlist (`localhost` / `127.0.0.1` / `::1`); it adds no authority beyond what `ssh ... 'nc 127.0.0.1 PORT'` already provides via a session channel today, so the operator who can pass the OS-password gate already has equivalent reach. `direct-streamlocal@openssh.com` is gated by the same `SSHAllowLocalForward` toggle and by a unix-socket-path allowlist: the dynamic podman-socket candidates `DetectPodman()` probes (rootless `/run/user/<uid>/podman/podman.sock`, system `/run/podman/podman.sock`, macOS machine paths) plus the canonical docker sockets, plus operator-supplied paths in `FileConfig.SSHForwardSockets`. The allowlist is exact-match after `filepath.Clean` (so `/run/podman/../podman/podman.sock` resolves to the canonical form before lookup) — no globs, no symlink-following. This is what makes `podman --connection=<host>` work end-to-end through an ssh-scheme outbound; docker's `DOCKER_HOST=ssh://…` already rode the `exec` channel via `docker system dial-stdio` and didn't need streamlocal. See `docs/remote-podman.md` for the operator-facing setup. `tcpip-forward` / `cancel-tcpip-forward` global requests (`ssh -R`) are also honored — gated by `FileConfig.SSHAllowRemoteForward` (default on) and by the same loopback-only allowlist applied to the **bind** address (`allowTCPIPForwardBind`). A per-conn `forwardRegistry` tracks listeners; teardown is `defer fwds.closeAll()` on the SSH conn plus the `cancel-tcpip-forward` path. Each accepted connection on a `tcpip-forward` listener is pushed back as a `forwarded-tcpip` channel and byte-bridged with the same `io.Copy` pattern as `direct-tcpip`. The session-channel request loop also accepts `subsystem "sftp"` when `FileConfig.SFTPEnabled` (default on); the SFTP server is `github.com/pkg/sftp` wired straight onto the channel, scoped only by the OS user's filesystem permissions. Modern openssh `scp` (8.8+) uses SFTP under the hood, so this is what makes `scp host:foo .` work — without it scp falls back to `subsystem request failed`. Legacy `scp -O` rides the existing `exec` channel and worked before this. `pty-req` propagates the client's `TERM` into the runner env via `outshell.SessionOptions.Term` so `vim`/`htop`/`less` get a real terminal type instead of inheriting the daemon's (usually empty) TERM.
- **Host key (`internal/agent/hostkey.go`)**: persistent ed25519 keypair at `<UserConfigDir>/matrix/ssh_host_ed25519` (mode 0600). Kept out of `agent.json` *on purpose* so that re-pairing — which rewrites `agent.json` — does not regenerate the identity and trigger `REMOTE HOST IDENTIFICATION HAS CHANGED` for clients with cached `known_hosts`.
- **`outpost connect <host>` (`cmd/outpost/connect.go`)**: CLI mirror of the Periscope "Connect" button. Resolves the host's cloudbox view first (`/api/v1/ssh/hosts`: reported `os_user` + `shared` flag; a host we do not own is listed only when its `ssh` app is shared with this account — shares are per app, a built-in included); for such a shared host it skips the password prompt entirely (cloudbox mints the sharee cookie from the `(host, ssh)` grant and never reads the password), otherwise prompts for the OS password and resolves the username (CLI flag → reported `os_user` → local `$USER`). POSTs to `<server>/matrix/h/<host>/elev/ssh` with the local outpost's bearer `access_token`, and caches the returned `matrix_elev` cookie at `~/.cache/outpost/sessions/<host>.cookie`. Reads the cookie off `resp.Cookies()` directly rather than via cookiejar — cloudbox scopes the cookie's Path to the data URL (`/matrix/h/<host>/ssh`), which is a sibling of the POST URL (`/matrix/h/<host>/elev/ssh`), so the jar would (correctly) drop it. Subsequent `ssh-proxy` runs ride on that cookie until idle (1 h) / absolute (8 h) expiry. `--stdin` reads the password from stdin for non-interactive agentic callers. `--keep-alive` holds the process open and pings `/matrix/h/<host>/elev/ssh/ping` every 30 min to slide the idle TTL (cloudbox refreshes Set-Cookie past the halfway mark; we capture the refreshed value via `resp.Cookies()` and atomically rewrite the cache file). The process exits non-zero on 401/403 so a supervisor wrapper can re-elevate with a fresh password; SIGTERM/SIGINT exits cleanly. Use for long-running agentic flows that would otherwise hit `EAUTHREQUIRED` mid-run.
- **`outpost ssh-proxy <host>` (`cmd/outpost/ssh.go`)**: meant as a `ProxyCommand` in `~/.ssh/config`. Opens a WebSocket to `<cloudbox>/matrix/h/<host>/ssh` with the persisted bearer token, attaches the cached `matrix_elev` cookie if present, and pipes stdin↔WS↔stdout. Local `ssh` does the SSH protocol on top.
- **`outpost ssh-config`**: emits `~/.ssh/config` stanzas for hosts visible to this account (uses the same persisted bearer token).
- **`outpost sshd` (`cmd/outpost/sshd.go`)**: standalone foreground LAN SSH server — the same in-process server (`agent.ServeLANSSH`, same persistent host key, shell + exec + SFTP + forwarding), bound to a plain TCP port (default `:2222`, all interfaces) with **no daemon, no pairing, and no cloudbox** required. Drop-in user-space sshd for machines without one (default macOS / Windows) and for bootstrap ("target machine has only the outpost binary; drive setup from a laptop over the LAN"). Auth is the OS-password gate plus public keys from `--authorized-keys` (default `~/.ssh/authorized_keys`; no vouching paths exist on this listener). Advertises over mDNS by default (`--no-mdns` opts out) so sibling machines find it by name. Paired extras (peer direct-tcpip allowlist, cloudbox-tunneled `ssh -J` hops) light up opportunistically when an `agent.json` with an `access_token` is present. The always-on daemon-managed variant of the same thing is the `outpost.sshd` service unit (next bullet but one): same server, same host key, supervised across logout and reboot, key auth from its managed store (`<config-dir>/sshd_authorized_keys`, `outpost ssh authorize add|rm|ls`).
- **Client-side no-cloudbox fallback (`dialOutpostHost` / `dialSSHTargetChain`)**: the `outpost ssh` / `scp` / `shasum` / `ssh sftp` client family never *requires* cloudbox. An explicit port (`outpost ssh user@host:2222`, `scp -P 2222`, `shasum -P 2222`) forces a plain TCP dial; so does a `.local` host name or an IP literal (`isLANAddressLiteral` — RFC 6762 names and IPs can never be cloudbox host names, so the cloudbox detour would only burn a round-trip + password prompt before falling back anyway); an unpaired machine automatically takes the LAN path (mDNS lan-ssh endpoint lookup, else `host:2222`); a paired machine falls back to the same LAN path when the whole cloudbox-assisted flow fails (internet down). LAN-direct auth is the remote OS password via `sshclient.Config.Auth` (TTY prompt, or `$OUTPOST_SSH_PASSWORD` for non-interactive callers), host key pinned TOFU into the same known_hosts. Saved `--direct` targets likewise no longer demand pairing.

### Outbound mounts (`internal/agent/outbound.go`)

`OutboundManager` registers local-mount-path → remote-outpost-app mappings. Lifecycle for one mount:

```
  Register      Connect(pw)           Disconnect / pinger-failure
cfg only ── elev cookie + pinger ── back to cfg-only
```

`Connect` calls cloudbox's elevate endpoint with `Bearer <access_token>` + `{user, password}`:
- http/tcp scheme → `POST /matrix/h/<host>/elev/app/<name>` (cookie Path scopes to `/matrix/h/<host>/app/<name>` — two mounts to the same remote host have isolated cookies)
- ssh scheme → `POST /matrix/h/<host>/elev/ssh` (cookie Path scopes to `/matrix/h/<host>/ssh`)

`/elev/` is a literal path segment in the cloudbox routing tree (not a suffix), introduced to avoid collision with gin's catch-all wildcard on `/matrix/h/:host/app/:name`. The legacy `/matrix/h/<host>/elevate` returns 410; its hint message names a suffix-style URL that **doesn't actually exist** — the real routes all sit under `/matrix/h/<host>/elev/...`.

Captures the `matrix_elev` cookie and starts a 4-minute pinger (`/matrix/h/<host>/elev/<app|ssh>/ping`) to slide the idle TTL. `Disconnect` (or a pinger failure indicating absolute expiry) drops the cookie; the operator must `Connect` again. Cookies are **never** persisted to disk — only `conf.OutboundConfig` is (stored in `FileConfig.Outbound`). Outbound paths share the local `NoRoute` namespace with custom apps — the admin handler refuses to register an outbound that would shadow a local app name.

The manager is only constructed when `fc.AccessToken` is present, so unpaired outposts don't expose the outbound endpoints.

**Three transports:** `OutboundConfig.Scheme` selects:
- `http` (default) — admin-UI subpath at `http://localhost:17777/<path>/...` proxied through cloudbox to the remote app's HTTP endpoint.
- `tcp` — a `127.0.0.1:<local_port>` listener that byte-bridges every accepted TCP conn to the remote outpost via WSS to `/matrix/h/<host>/app/<name>/`. Requires a matching `tcp`-scheme `AppConfig` on the remote outpost. Lets unmodified clients reach non-HTTP services hosted on the remote machine — `psql -h 127.0.0.1 -p <local_port>`, `mysql -h 127.0.0.1 -P <local_port>`, etc.
- `ssh` — same listener+WS-bridge shape as `tcp`, but the bridge targets the remote outpost's **built-in `/ssh` endpoint** (the in-process `golang.org/x/crypto/ssh` server) directly, dialing `wss://<cloudbox>/matrix/h/<host>/ssh`. No `AppConfig` on the remote required. The `Name` field is ignored. Elevate flow uses the per-builtin cloudbox endpoint `POST /matrix/h/<host>/elev/ssh` (with `elev` as a literal segment — *not* `/matrix/h/<host>/ssh/elevate`, even though the 410 handler that replaced the legacy host-wide `/matrix/h/<host>/elevate` hints at the suffix form; the real route uses `/elev/` to avoid colliding with gin's catch-all on `/matrix/h/:host/app/:name`). Pinger hits `/matrix/h/<host>/elev/ssh/ping`. Use case: `ssh -p <local_port> alice@127.0.0.1` from a roaming host-a to reach a paired outpost's built-in SSH without needing a host-OS sshd port mapping.

TCP-mode wire flow (one accepted conn):

```
ssh / psql / …                    127.0.0.1:<local_port>            local outpost
                       ──────────►                       ──► tcpAcceptLoop
                                                            └─► websocket.Dial wss://<cloudbox>/matrix/h/<host>/app/<name>/
                                                                with Bearer + matrix_elev cookie
                                                                bytes flow both ways through NetConn
```

On the remote outpost, the same `/app/:name/*p` route inspects the registered app's scheme — for `tcp`, it accepts the WS upgrade and dials the configured `host:port` (e.g. `127.0.0.1:22`, `127.0.0.1:5432`) and byte-splices. See `serveTCPBridge` in `apps.go`.

Constraints / behavior:
- Connect binds the listener synchronously; an `EADDRINUSE` surfaces to the caller instead of getting buried in a goroutine.
- The admin handler refuses two `tcp` outbounds that want the same `local_port`.
- `Register` now tears down a surviving connection whenever the persisted cfg row changed (any field — scheme, local_port, name, host, user) so a stale listener can't keep the old port bound.
- HTTP requests to a `tcp`-scheme outbound at the loopback subpath return 400 — that's a category error (use the TCP port, not the admin UI).

**Cloudbox assumption:** the cloud route at `/matrix/h/<host>/app/<name>/...` must transparently forward WebSocket upgrades. `httputil.ReverseProxy` handles this natively, so a standard reverse-proxy setup in cloudbox needs no change for TCP mode to work end-to-end.

### Built-in proxy apps (`internal/agent/builtin_apps.go`)

Optional local-daemon proxies: `podman` and `ollama`. `DetectPodman()` probes the usual rootless/root socket paths; `DetectOllama()` probes `http://127.0.0.1:11434`. The returned `BuiltinTarget{Available bool, Socket/URL string}` is what the admin UI renders as host DETECTION (it no longer carries an `Enabled` field).

**Both are service units now**, not boot toggles: `outpost.podman` and `outpost.ollama` (`cmd/outpost/capability_podman.go`, `capability_ollama.go`). The capability registers the mount from the detected endpoint on Activate and unregisters it on Deactivate, and its Health re-probes — so a daemon the operator stopped takes its app route (and, for ollama, the `llm` advertisement cloudbox routes inference by) with it, instead of leaving a tile that 502s. There is no `podman_enabled` / `ollama_enabled` key; `settings.socket` / `settings.url` are the operator's override for a non-standard endpoint.

**`BuiltinTarget.Scheme` is authoritative — never hardcode `"unix"` at a
registration site.** Podman's endpoint is platform-dependent, and
`internal/agent/localsock` owns the "which transport does this path
imply" decision (`Scheme`/`Normalize`/`Dial`/`Probe`, with the named-pipe
half in `pipe_{windows,other}.go`). On Windows, `podman machine start`
publishes the SAME libpod API on three endpoints via `win-sshproxy.exe`:
`\\.\pipe\podman-<machine>`, `\\.\pipe\docker_engine` (when that global
name is free), and an AF_UNIX socket at
`%TEMP%\podman\<machine>-api.sock`. So `podmanCandidates()` enumerates
the `\\.\pipe\` namespace for the `podman-` prefix (there is no glob for
that namespace, and the machine name is operator-chosen — bashy names its
isolated VM `bashy`, upstream defaults to `podman-machine-default`), then
the api.sock glob, then `docker_engine` LAST because that name may
instead be held by Docker Desktop, whose dockerd answers a connect but
404s the `/libpod/` tree. Two Windows-specific traps worth knowing:
AF_UNIX **does** work on Windows (10 1803+), but Windows reports a
socket as a REGULAR FILE with no `os.ModeSocket` bit, so a mode-based
probe rejects a perfectly good endpoint; and a bare `podman machine
start` there can succeed while publishing NO endpoint at all when it
can't find `win-sshproxy.exe` (see the cluster section below).

### Container sandbox provider (`internal/agent/sandbox/`)

A third mount, `sandbox` (`BuiltinSandbox`, the `outpost.sandbox` unit), registers a SEPARATE app on the same podman socket `DetectPodman()` finds — but wraps the proxy with a **filter** so it is safe to expose to a thin client or an untrusted tenant, unlike the raw `/app/podman/` passthrough (which stays admin-only for trusted self-use). The package mirrors `internal/agent/ollama/`:

- `filter.go` — the security core. An `http` middleware that vets `POST .../containers/create` and `.../exec` bodies in BOTH wire shapes (docker-compat PascalCase `HostConfig`, and libpod lowercase SpecGenerator — ycode's gateway drives the latter). It denies `privileged`, host network/PID/IPC/UTS/user/cgroup namespaces, host bind mounts outside `ScratchHostPrefix`, added capabilities, device passthrough, and confinement-disabling `security-opt`/`selinux_opt`; it injects/clamps per-request memory/CPU/pids caps. Default-deny: an unparseable create body is rejected, never forwarded.
- `policy.go` — `Policy{MaxMemoryBytes, NanoCPUs, PidsLimit, MaxContainers, AllowedImages, ScratchHostPrefix}`, built by `sandboxPolicy(cfg)` from the unit's `settings` (`max_memory_mb`, `cpus`, `pids_limit`, `max_containers`, `allowed_images`, `scratch_dir`). Escape knobs are NOT declarable — the mount always strips them, so no setting can widen the sandbox.
- `service.go` / `counter.go` / `types.go` — glue + in-flight counter + the `CapacityReport` wire shape. `WrapProxy` runs `filter → counter → proxy`; `CapacityHandler` serves `/app/sandbox/_pool/capacity`.
- `prewarm.go` — a self-contained libpod image client (stdlib only, no vknode dependency) that pre-pulls the runnable images (`sandbox_prewarm_images`, defaulting to the concrete `sandbox_allowed_images` entries) so a remote create+start skips the image-pull cost — the dominant cold-start latency. A transparent pre-warmed *container* pool can't work at the raw-docker layer (the caller picks image/cmd/env at create time), so pre-pulling is the correct Phase-A warm. Started under the errgroup in `main.go` (like the ollama watcher); readiness surfaces in `CapacityReport.WarmImages`.

Wiring lives in `sandboxCapability.Activate` (symmetric with ollama): `RegisterFromConfig({Name:"sandbox", Scheme: bt.Scheme, Socket, RequireLogin:true})` then `SetCapabilities("sandbox", {Type:"sandbox"})` + `SetProxyWrap(svc.WrapProxy)` + `AddIntercept("/_pool/capacity", svc.CapacityHandler())`, plus the prewarmer goroutine. Cloudbox discovers sandbox hosts via the `{type:"sandbox"}` capability on `/apps` and can probe the capacity endpoint for load-aware routing — the same pattern the LLM pool uses. A policy change applies LIVE (Configure rebuilds the filter; the filter reads the policy per request), so `--service-set sandbox.settings.max_memory_mb=2048` needs no restart. See `docs/settings.md` for the full settings table.

### Fleet inventory push (`internal/agent/fleetreg/`)

The tool/agent/skill counterpart of the Ollama model registry below, and
deliberately the same shape: the host is the source of truth about itself, the
cloud is a cache of that truth behind a freshness clock, and a timestamp-free
content hash lets an unchanged snapshot cost one touch instead of a rewrite.

`Watcher.Snapshot()` reads the local fleet registry straight out of
`coreutils/pkg/fleet` — a library call, not a `bashy` shell-out, so a host with
no bashy binary installed still reports a fleet (the compiled-in baseline is
part of the library). It reports three kinds: `tool` (the `kind: cli` subset
only — a function kit is not something this host can be asked to launch, so
reporting one would advertise a capability that does not exist; a tool whose
launch template has no `{model}` placeholder is flagged "cannot select a
model"), `agent` (whose `Detail` is the `tool:model` binding — a peer deciding
whether to send work here needs the model, not just a nickname), and `skill`.

`Run` pushes on change or on a heartbeat to `POST /api/v1/fleet/registry` with
`Authorization: Bearer <access_token>`; the token must carry `fleet:registry`.
Error contract matches the LLM registry because the retry logic is the same:
4xx is fatal (revoked token / missing scope / host not registered under this
owner) and is not retried until config changes; 5xx and transport errors retry
on the next tick. A failed push never takes the daemon down — the inventory is
a convenience for peers, not a dependency of anything running here.

Wired in `cmd/outpost/main.go`'s errgroup next to the upgrade puller, guarded by
`fc.AccessToken != ""` (paired-only). It deliberately does **not** import
`coreutils/pkg/skills` — that package pulls the dhnt skill-CNL runtime, and
outpost is the lean mesh supervisor; skill *names* are read as directory names
via `assetring.FolderDir`, which is all an inventory needs.

### Ollama LLM pool (`internal/agent/ollama/`)

Beyond the per-host `/app/ollama/...` proxy described above, an outpost can join a **multi-host virtual LLM pool** that cloudbox fronts as a single OpenAI-compatible endpoint (`/v1/chat/completions`, `/v1/models`, etc.). The pool routes by model presence: a request for `llama3.2:1b` lands on whichever participating outpost actually has that model loaded. The outpost-side contribution is three small surfaces — registry push, capacity hint, and capabilities advertisement — all owned by the `outpost.ollama-pool` unit, a strict extension of the `outpost.ollama` proxy unit (its declaration carries `requires:` the proxy, and activation refuses with that reason when the proxy is down).

- **Registry push (`internal/agent/ollama/watcher.go`)** — every 30 s the watcher GETs the local daemon's `/api/tags`, diffs against the last published snapshot, and (on change OR every 5 min as a heartbeat) POSTs to `<cloudbox>/api/v1/llm/registry` with `Authorization: Bearer <access_token>`. Payload is `RegistryPushPayload{agent_name, version, heartbeat_at, models:[], capacity:{}}` defined in `types.go`. A 401 from cloudbox returns `ErrAuthRevoked` (pairing was pulled cloud-side); 5xx / network errors back off exponentially (5 s → 5 min cap) and retry. No access_token == no-op (the watcher logs once and blocks on ctx). Started under the same errgroup as the tunnel in `cmd/outpost/main.go`.
- **Capacity probe (`/app/ollama/_pool/capacity`)** — a per-app intercept mounted on the same `/app/ollama/*` tree the daemon proxy uses, so cloudbox reaches it through the existing per-(host, app) `matrix_elev` cookie authority. Returns `CapacityReport{max_parallel, in_flight}` as JSON. `max_parallel` is read once at boot from `$OLLAMA_NUM_PARALLEL` (default 4); `in_flight` is a live atomic counter incremented by `Counter.Wrap` for the duration of any request whose path matches a generation endpoint (`/api/chat`, `/api/generate`, `/api/embed*`, `/v1/chat/completions`, `/v1/completions`, `/v1/embeddings`). Non-generation paths (`/api/tags`, `/api/show`, `/api/ps`) pass through without bumping the counter. Same counter is shared with the watcher so push payload + capacity endpoint report identical numbers.
- **Capabilities advertisement** — when the ollama built-in registers, `apps.SetCapabilities("ollama", &AppCapabilities{Type:"llm"})` decorates the `/apps` entry so cloudbox's pool router can discover ollama-bearing outposts without a separate probe. `AppEntry.Capabilities` is `omitempty` — old cloudbox ignores the field.

**AppRegistry extension surface** (used by the ollama wiring, generic enough for future built-ins):
- `AddIntercept(name, prefix, http.Handler)` — binds a path-prefix handler that pre-empts the reverse proxy for matching requests under one app. Segment-anchored prefix match (so `/_pool` hits `/_pool/capacity` but not `/_poolish`). Used to mount metadata endpoints on the same auth-gated tree as the app itself.
- `SetProxyWrap(name, func(http.Handler) http.Handler)` — wraps the reverse proxy with middleware. Used for the in-flight counter. Passing nil clears.
- `SetCapabilities(name, *AppCapabilities)` — decorates an existing entry with a typed-app descriptor. No-op when name is unknown (so a typo at boot doesn't crash).

The `outpost.ollama-pool` unit's `enabled` bit is the operator switch (`outpost builtins set --service ollama-pool=on`; the admin UI's Services section renders it). Pool participation needs the proxy unit active + a cloudbox pairing. The push payload folds in the warm budget from the `outpost.warm` unit, the direct-LAN URL from the `outpost.lan-inference` unit's **bound** port, and the sharded-model descriptor from the `outpost.shard` unit's live manager — each read through that capability rather than from a config key, so a unit the operator just disabled stops being advertised. Push protocol contract lives in `internal/agent/ollama/types.go` — cloudbox decodes the same types from the request body.

### Intra-home distributed inference / sharding (`internal/agent/clusterllm/`)

The LLM pool above load-balances across single-box daemons — it can route a model to a box that has it, but it can't run a model **bigger than any one box's VRAM**. Intra-home *sharding* lets several boxes on one LAN cooperatively serve a model none could hold alone (e.g. a 70B across 2–3 consumer boxes). The principle is **wrap a runtime, don't build one**: the actual tensor/pipeline split is done by an external distributed-inference backend (GPUStack multi-node vLLM, Prima.cpp, llama.cpp `--rpc`, …); the outpost just **detects it, measures its aggregate capacity, and advertises the home to cloudbox as one logical big-VRAM host**.

- **Detection + aggregation (`clusterllm/{detect,capacity}.go`)** — gated on `fc.ClusterLLMOn()` (non-empty `cluster_llm_endpoint`). `Detector.Info(ctx)` probes the backend's reachability and, when a `cluster_llm_api_key` is set, aggregates total VRAM + worker count off the backend's management API (GPUStack `/v2|/v1/gpu-devices` today; `BackendGPUStack` is an extensible constant). Inert-on-failure: any probe error degrades to `MaxModelBytes=0`, leaving the cloudbox-side size filter off.
- **Advertisement** — `cmd/outpost/main.go`'s `clusterSourceAdapter` bridges the detector to the watcher's `ClusterSource`; the registry push then carries an optional `Cluster{max_model_bytes, member_count, backend}` substruct (`types.go`), folded into the content hash (`content_hash.go` `clusterHashTag`) so a membership change re-pushes. The cloud side reads `max_model_bytes` to size-gate routing — a too-big model is routed only to homes whose cluster can hold it — and surfaces the cluster on its public model list (the `x_cluster` field on `/v1/models`).

**The serving path — two backend modes:**

1. **Ollama-API backend (zero extra code, recommended).** If the cluster head speaks the Ollama API (a distributed-Ollama / `--rpc` head, or any Ollama-compatible front), point the outpost's Ollama target at it: `OLLAMA_HOST=http://<cluster-head>:<port>`. Then **inventory and serving both flow to the cluster** through the existing `/app/ollama/*` proxy + watcher — nothing else changes — while `cluster_llm_endpoint` (the management API) supplies the VRAM aggregation. This is the closed, working path.
2. **OpenAI-only backend (e.g. GPUStack).** GPUStack serves OpenAI (`/v1-openai/...`) but **not** Ollama's `/api/tags`/`/api/show`, so the Ollama-native watcher can't inventory it directly. Closing this path needs an OpenAI↔Ollama inventory+serving shim in the outpost — a real change that must be validated against a live backend; **tracked as a follow-on**, not yet wired. Until then GPUStack is usable for VRAM advertisement + cloudbox-side selection but a home wanting GPUStack serving uses mode 1 (front GPUStack with an Ollama-compatible endpoint) or runs an Ollama-API cluster backend.

**Config:** `ClusterLLMEndpoint` / `ClusterLLMAPIKey` in `FileConfig` (`ClusterLLMOn()`), four-surface (admincore / MCP / CLI `--cluster-llm-endpoint,--cluster-llm-api-key` / admin UI), key redacted from `SafeView`. **Demo recipe** (intra-LAN): stand up the backend across 2–3 LAN boxes serving a 70B; point the outpost's Ollama target at the cluster head (mode 1) and set `cluster_llm_endpoint`/`cluster_llm_api_key`; `outpost status --json` shows the cluster member count + aggregate VRAM; a request for the 70B through cloudbox `/v1/chat/completions` routes to this home and streams back. A model larger than the aggregate VRAM is dropped by `clusterCanHold`. **WAN/cross-home sharding** is deliberately out for now (tensor-parallel is latency-infeasible over WAN; pipeline/swarm — the Petals model — is viable-but-bounded and would need a peer↔peer data plane the star topology lacks, e.g. via libp2p; a Phase-3+ extension).

### libp2p mesh data plane (`internal/agent/mesh/`)

The peer↔peer data plane the star topology lacks — a libp2p host per outpost so
two paired machines can exchange bytes *directly* (hole-punched), not doubled
through the ~100 ms cloudbox relay. It is the robust, secure, NAT-traversing
**transport** under shard-RPC (a loopback `rpc-server` forwarded over the mesh —
the durable answer to llama.cpp RPC's fragile-over-wifi raw TCP), peer-backup, and
the broader resource fabric. cloudbox is the rendezvous/signaler; data goes
peer-to-peer direct, relay only as fallback. Design + rationale:
`docs/libp2p-mesh-transport.md` (umbrella).

- **`mesh.New(Config)` / `Host.Run(ctx)`** — a `go-libp2p` host with TCP+QUIC
  transports, Noise/TLS security, yamux, AutoNAT (`EnableNATService`), and **DCUtR
  hole-punching** (`EnableHolePunching`), so it forms direct links across NATs and
  different subnets once a rendezvous supplies peer addresses. Constructed next to
  the peerplane block in `cmd/outpost/main.go` (gated on `fc.MeshOn() && AccessToken`),
  run in the same errgroup, closed on ctx-cancel. `Host.Status()` (peer ID / listen
  addrs / connected-peer count) feeds `SafeView.Mesh` via the `admincore.MeshStatus`
  closure — same closure pattern as `PeerTiers`.
- **Identity (`mesh/key.go`)** — a persistent ed25519 key at
  `<ConfigDir>/mesh_ed25519` (mode 0600), mirroring `hostkey.go`: its own file so
  re-pairing (which rewrites `agent.json`) doesn't churn the peer ID — a stable peer
  ID is what lets cloudbox keep routing rendezvous to this host.
- **Config:** `MeshEnabled` (`MeshOn()`) + `MeshPort` in `FileConfig` (default OFF;
  needs pairing — cloudbox is the rendezvous). Four-surface: `admincore.SetBuiltins`
  (`Mesh`/`MeshPort` params, in the `updateModeOnly` restart guard), the
  `outpost_set_builtins` MCP args, CLI `builtins set --mesh=on/off --mesh-port`, and
  the `mesh_enabled` SafeView row. Built at boot → toggling restarts.
- **Rendezvous (`mesh/rendezvous.go`)** — wires the host to cloudbox's
  peer-signal surface (`/api/v1/peer/{announce,connect,inbox}` — the *sole*
  rendezvous; no third-party discovery). Each 60 s tick it announces this host's
  peer id + dialable multiaddrs, fetches the paired-host list (`peerstatus.Fetch`
  → `/api/v1/peers`), `Connect`s to each online peer (which also enqueues a
  reciprocal notice), and dials it; `drainInbox` dials back requesters (the
  source side of a DCUtR hole-punch, so both ends dial at once). Reuses
  `peerplane.Client` (announce/connect/inbox) + the outpost's existing cloudbox
  credentials — no new scope. Constructed next to the host in `main.go`, run in
  the errgroup. cloudbox brokers the introduction; the bytes then go
  peer-to-peer (relay only on hole-punch failure). **One PeerNode row per host,
  two announcers:** the peer-plane RTT prober (`peerplane.Service`) and this
  rendezvous both `POST /api/v1/peer/announce`, and cloudbox overwrites
  `peer_id` + `candidates` wholesale on every call (only `services` is
  leave-untouched-when-omitted). So the two are cross-wired in `main.go`: the
  prober co-announces the mesh identity (`Service.SetIdentity` → mesh peer id +
  `Host.DialableAddrs()`) and the rendezvous folds the prober's `ip:port`
  candidates into its own announce (`SetExtraCandidates` ← `Service.Candidates`).
  Before that, the prober's blank peer id erased the mesh identity every 60 s
  and `/api/v1/peer/resolve` (which skips rows with no peer id) dropped the
  host — `outpost mesh dial ssh` flapped between "resolved" and `no reachable
  peer exposes service "ssh"` on every host running both, even though `mesh
  status` on the host listed `ssh` the whole time.
- **Forwarder (`mesh/forward.go`)** — the generic loopback-TCP-over-mesh
  transport everything else rides on (stream protocol `/dhnt/mesh/forward/1.0.0`,
  owned by the host, `host.Forwarder()`). Two halves: the **exposer** (worker)
  `Expose(name, "127.0.0.1:port")`s allowlisted local services + a stream handler
  bridges inbound streams to them; the **dialer** (client/leader)
  `Listen(local, peerID, service)` opens a local TCP listener that bridges every
  accepted connection over a fresh mesh stream to that `(peer, service)`. **Only
  allowlisted services are reachable** — a connected peer can never dial an
  arbitrary local port (the safety boundary). This is the transport under
  shard-RPC (a loopback `rpc-server` Expose()d on the worker, the leader's
  `llama-server` pointed at a local `Listen()` address) and peer-backup. Tested
  end-to-end (echo round-trips TCP→listener→stream→handler→echo; unknown service
  refused).
- **Wrap harness — persistent service exposure (`FileConfig.MeshServices`).** The
  declarative form of `mesh expose`: a `[]MeshService{Name,Addr}` the daemon
  **auto-exposes when the mesh host comes up** (boot loop in `main.go`), so a
  service stays reachable by name across restarts. Four-surface:
  `admincore.MeshService{Upsert,Delete,Services}` (persist + live-apply via the
  forwarder), `outpost_mesh_service_{set,rm}` + `outpost_mesh_services` MCP, and
  `outpost mesh service {add,rm,ls}` CLI. **This is the wrap‑harness foundation**
  (docs/mesh-app-platform.md): expose any tool you run — e.g. a git server
  (`outpost mesh service add git 127.0.0.1:3000`) or an OCI registry
  (`… add registry 127.0.0.1:5000`) — over the mesh persistently; a peer reaches
  it with `outpost mesh listen <peer-id> git`.
- **Service units — one model for every daemon (Sprint 418 S18).** Long-lived
  services are **not** outpost toggles any more. Each is a YAML **unit** in
  fleet's registry rings (`yoke/pkg/fleet` `Service`: `exec`, `ports`, `health`,
  `restart`, `requires`, `secrets`, `settings`, `expose.app`, `expose.mesh`,
  `enabled`), and three programs divide the work on the inetd/systemd split:
  `bashy service` owns the declarations and their desired state (systemctl),
  `bashy supervisord` is the monitor that keeps enabled units up (inetd), and
  `outpost supervisord` is init, watching exactly the outpost daemon and that
  monitor (systemd) — never an individual service.

  The **daemon** (`internal/agent/svcunit`, wired in `cmd/outpost/services.go`)
  does two things with units and nothing else:
  1. **Publishes what they declare.** `expose.app` becomes a matrix-tunnel app
     route via `AppRegistry.RegisterWithMeta`; each `expose.mesh` becomes a
     `Forwarder.Expose` name. Published while the monitor reports `active` or
     `degraded` (`service.State.Exposed`), **withdrawn otherwise** — a disabled,
     failed, starting or stopping unit is not advertised.
  2. **Hosts in-process capabilities.** A unit with `provider: internal` +
     `owner: outpost` names a capability the daemon registered
     (`cmd/outpost/capabilities.go`, `svcunit.Capability`'s four closures). No
     child, no pid, and no feature flag beside the unit's `enabled` bit.

  **Declarations are read and written IN PROCESS** through fleet's Go API
  (`svcunit.Store` → `fleet.Catalog`), not by shelling out: `outpost builtins
  set --service meet=on` and `bashy service enable meet` are one write of one
  sparse overlay through one set of rules (including the port-conflict check).
  Only two things use the bashy CLI: a PROCESS unit's runtime state
  (`bashy service status --json`, the monitor's own facade — `svcunit.Monitor`),
  and a dotted-path declaration override (`bashy service set`, because fleet's
  path editor is unexported). Toggles apply **live** — the monitor reconciles the
  process, `Reconciler.Kick` republishes exposure, and the result reports
  `services_applied` with no restart.

  Read surfaces, all the same join: `outpost services`, `GET /api/services`,
  the `outpost://services` MCP resource, `SafeView.services`. An unreachable
  monitor reports `monitor_reachable:false` and keeps an enabled unit's
  exposure (reported `degraded`) rather than tearing down a healthy host; a
  *disabled* unit is withdrawn regardless, since that comes from the local
  declaration.

  **Trusted cloud identity:** a unit's `expose.app.trust_cloud_identity` asks
  for the signed-header contract; the declaration never holds the key (its
  `secrets` are vault references), so outpost mints one lazily into the
  daemon-internal `service_sso` map keyed by app route and persists it. A unit
  that asks and cannot get one is refused, not published unsigned.

  **Retired in the same pass** — no compatibility reader, by operator
  clarification 2026-10-10: `agent.json` `bashy_services`, `bashy_apps_enabled`,
  `bashy_apps_port`, `meet_enabled`, `meet_port`, `loom_enabled`, `loom_port`,
  `supervised`; `conf.BashyService`, `DefaultBashyServices`,
  `SupervisedProgram`, `EnsureBashyServiceSSOSecrets`; `effectiveBashyServices`,
  `registerBashyServiceApps`, `startBashyServiceSupervisors`,
  `superviseBashyService`, `startBashyService`, `bashyServiceRunning` (the 30 s
  "grep `bashy X status` for the word stopped" poller, which had no health
  check, no start limit, and never withdrew a dead service's routes); and the
  never-wired `internal/agent/apphealth`. `--loom`, `--meet` and `--bashy-apps`
  are replaced by the generic `--service NAME=on|off` /
  `--service-set NAME.PATH=VALUE` pair. Custom supervised programs are custom
  process units. act_runner's default instance now reads loom's declared port
  (`localForgeURL`) instead of a second copy in `agent.json`.

  **Bashy companion contract (Sprint 386 target):** resolve the
  executable-directory sibling before `$OUTPOST_BASHY_BIN`, PATH, `~/bin`,
  `~/.local/bin` and the verified binmgr cache. Auto-acquisition remains
  throttled; offline mode refuses network acquisition. `bashy_version`
  (`FileConfig.BashyVersion`, admincore/MCP/CLI/UI) retains an explicit
  operator pin; the default companion release derives from outpost's own
  release stamp rather than an independent constant. Empty configuration must
  not silently follow newest on tagged builds. Untagged development fallback is
  separate and explicit. Installed shell sessions execute bashy and report a
  missing executable clearly; they do not fall back to an embedded interpreter.
  This paragraph describes the required Sprint 386 contract; check the active
  story evidence for delivery.

  **Status (2026-10-11):** the outpost side is complete and unit-tested. The
  producers are not published yet — the installed bashy has neither
  `bashy service` (yoke S15 is merged at source) nor the monitor meaning of
  `bashy supervisord` (S16/S19 in flight). Until they ship, the daemon's
  declaration reads find only the embedded seeds and the status call fails, so
  exposure degrades as documented above. The subsystems that still carry their
  own boot wiring move behind the internal provider by adding a declaration
  (S17) plus one entry in `outpostCapabilities()` — no other outpost
  change. The wrapped EXTERNAL tools are already off that list (next
  bullet), and so, as of Sprint 418 S18, are **all eleven in-process
  surfaces** (the bullet after it).
- **Wrapped external tools are service units, not outpost toggles (Sprint 418
  S18 child).** Zot (OCI registry: images + Ollama models), SeaweedFS (object
  store / S3 gateway), Kopia (snapshot-backup repo) and the Headlamp loopback
  forward are each a command, a port and a mesh name — exactly what
  `provider: process` expresses — so the monitor owns their children and the
  daemon owns only their publication (`expose.mesh` → `registry` / `s3` /
  `backup` / `headlamp`). `cmd/outpost/main.go` starts none of them, and
  `agent.json` has no `zot_*`, `seaweedfs_*`, `kopia_*`, `actrunner_*` or
  `headlamp_*` key (removed outright, no compatibility reader). The pins and
  provisioning are unchanged — still `binmgr` + `yoke/external/<tool>`,
  reached through `bashy <tool> serve` or a unit's own `download:` pin, none
  compiled into outpost, each on its own release cadence. Three things got
  better in the move: a failed unit is **withdrawn** from the mesh (the old
  code exposed once and never withdrew), a failed fetch is **retried** under
  the unit's restart policy (it used to log once and give up until the next
  daemon restart), and the port exists in **one** place.
- **The retained in-process surfaces are service units too (Sprint 418 S18
  child).** Twelve subsystems keep their implementation inside the daemon
  but take their declaration, settings, enablement, status and exposure
  from the SAME machinery as a seeded built-in or a third-party YAML:
  `outpost.files` (the embedded File Browser; `settings.{scope,allow_write}`),
  `outpost.podman` (the raw admin-only libpod passthrough),
  `outpost.sandbox` (the filtered mount + capacity intercept + image
  prewarmer), `outpost.ollama` (the per-host proxy + `llm` descriptor +
  in-flight counter), `outpost.ollama-pool` (the registry push),
  `outpost.warm` (`settings.budget_frac`), `outpost.shard`
  (`settings.{role,peers,node_bytes,server_bin,worker_bin}`),
  `outpost.lan-inference` (a LAN listener on its **declared** port),
  `outpost.otel` (`settings.pool`), `outpost.ycode`
  (`settings.{share,require_login}`), `outpost.actrunner` (next bullet),
  and `outpost.sshd` (the LAN sshd: a listener on its **declared** port,
  default 2222; `settings.{port,authorized_keys,mdns}`).
  One file each: `cmd/outpost/capability_*.go`, registered in
  `outpostCapabilities()`.

  They are capabilities rather than process units because activation needs
  something only this process can do — a compiled-in handler, a detected
  and platform-dependent socket, a manifest-read bearer, this process's
  libp2p forwarder, a load sensor shared with cluster placement, a socket
  this process must accept on. What the
  declaration owns is everything decidable.

  The sshd unit is the one declared outside yoke's embedded seeds:
  outpost ensures it in the host-local ring (enabled by default,
  missing-only), because a seed it cannot ship cannot be default-on.
  It also serves before first pairing (the first-run branch drives the
  capability directly until the reconciler takes over), installs its own
  Windows firewall rule (degraded with the reason when it cannot), and
  advertises its lan-ssh endpoint over mDNS without `discovery_enabled`.

  **Retired outright, no compatibility reader:** `agent.json`'s `files_*`
  (except the daemon-internal `files_signing_key`), `podman_enabled`,
  `sandbox_*`, `ollama_enabled`, `ollama_pool_enabled`,
  `warm_serving_enabled`, `warm_budget_frac` (`warm_desired` stays — it is
  runtime state `/admin/warm` drives), `lan_inference_*`, `otel_*`,
  `ycode_*`, `ssh_listen_addr` and the whole `shard` block; `conf.ShardConfig`,
  `FilesOn`/`PodmanOn`/`SandboxOn`/`OllamaOn`/`OllamaPoolOn`/
  `WarmServingOn`/`WarmBudgetFracOrDefault`/`LANInferenceOn`/
  `LANInferencePortOrDefault`/`OtelOn`/`OtelPoolOn`/`YcodeOn`/
  `YcodeShareOn`/`YcodeShareRequireLoginOn`/`ShardOn`/`MeshNeeded`/
  `PeerPlaneNeeded`; `otel.YcodeSurfaceEnabled`; their admincore params,
  SafeView rows, MCP args, CLI flags and SPA toggles. `BuiltinView` lost
  its `Enabled` field — it reports DETECTION only, because desired state
  is the unit's.

  Three things got better, and they are why this is not tidying: a
  capability whose backend vanishes **withdraws its routes** (each Health
  re-probes — socket connect, `/api/tags`, the ycode manifest — and a
  failing one is cycled, where boot-time detection could only decide
  once); an enabled unit with no backend **refuses with the reason** on
  `outpost services` instead of logging one line and looking fine; and a
  setting exists in **one** place, so `--service-set
  sandbox.settings.max_memory_mb=2048` cannot drift from what the filter
  reads. Two daemon decisions still read declared desired state, because
  the mesh and peer plane are core functions rather than units:
  `capabilityEnabled(store, capShard)` brings both up when an enabled unit
  declares the shard capability — one read keyed off the capability id,
  replacing the `ShardOn()` cascade. `POST /admin/warm` now resolves the
  executor per request and answers 503-with-reason while the unit is down
  (it used to be unmounted, i.e. a 404 indistinguishable from an old
  outpost).
- **act_runner — the provisioning-handshake capability (`outpost.actrunner`;
  `cmd/outpost/capability_actrunner.go`).** The CI executor of
  the local-p2p-CICD loop (dhnt/docs/local-p2p-cicd.md): loom Actions +
  act_runner + zot, one Gitea Actions run gating both humans and the weave
  fleet. It is a `provider: internal` / `owner: outpost` unit rather than a
  process unit because three of its inputs are not declarable: `act_runner
  register` is a **provisioning handshake** that must succeed (and be
  retried) before the daemon may run and the unit schema has no pre-start
  hook (the contract gap reported to yoke S17); the forge URL defaults to the
  **loom unit's own declared listener** (`localForgeURL`) and the sandbox
  executor's `DOCKER_HOST` comes from `bashy podman machine inspect`; and the
  job env carries the operator's **vault** secrets so a deploy step inherits
  `GITHUB_TOKEN` without a per-repo secret. Everything decidable is in the
  declaration (`settings.{instance,forge_unit,labels,sandbox,sandbox_image,
  docker_host,data_dir,version,name}`, token via a `secrets` vault ref as
  `ACTRUNNER_TOKEN`); the unit's `enabled` bit is the only switch. Unlike
  loom/zot it exposes nothing — it **dials OUT** to Gitea, NAT/mesh-friendly.
  An unresolvable instance or token is now a **refusal** with the reason (the
  old block logged "skipping" and left an enabled service looking fine while
  nothing ran). See `docs/settings.md` → "In-process capabilities".
- **Mobility-aware directory mirror (`FileConfig.Mirror`, `internal/agent/mirror`).**
  A continuous one-way live replica — distinct from `backup` (age-encrypted
  scheduled snapshots → cloudbox). Each `MirrorJob{Source, Service, LANOnly}`
  mirrors a local dir to the peer exposing mesh `Service` (an `rclone serve
  webdav` the replica runs), but **only while that pair is reachable** —
  mobility/dynamic-mesh is the premise. The `Supervisor` polls a `Linker`
  (`meshLinker` in `cmd/outpost`): **reachable → resume** (open a forward, run
  `coreutils/pkg/mirror` whose initial full sync is the **catch-up**), **remote/
  away → pause**. `LANOnly` gates "local" on a **direct (non-relayed) mesh
  connection** (`mesh.Host.HasDirectConn` — relay == remote), so a roaming node
  syncs at home, not over WAN. Engine = all-permissive (`rjeczalik/notify` MIT
  recursive watch + rclone MIT sync, no Syncthing code). Four-surface:
  `admincore.Mirror{Upsert,Delete}` (restart-triggering) + `outpost_mirror_{set,
  rm,list}` MCP + `outpost mirror {add,rm,ls}` CLI. Boot supervisor in `main.go`
  (needs the mesh + service resolver). See docs/external-binary-builtins.md.
- **Service registry — `mesh dial <service>` (zero-config consume).** The
  rendezvous advertises the forwarder's exposed service names to cloudbox
  (`announce` carries an optional `services` list — nil from the peer-plane RTT
  prober so it can't clobber it); `cloudbox PeerSignal.Resolve` + `GET
  /api/v1/peer/resolve?service=` answer "who runs `<service>`". A peer then runs
  `outpost mesh dial git` (admincore `MeshDial` → resolve → `MeshListen`) and
  gets a local forward addr without knowing the peer id — the MagicDNS analog.
  Cross-owner isolated. peerplane.Client gains `Resolve`; the resolver is wired
  via `admincore.Deps.MeshResolver` in `main.go`.
- **Status:** host + rendezvous + forwarder + **circuit relay** + **wrap harness**
  wired (sprint #8 P0 complete) — paired hosts discover + dial each other
  (same-LAN/vicinity direct, strict-NAT via the cloudbox relay + DCUtR) and carry
  loopback TCP services peer-to-peer, persistently. rpc-over-mesh proven on
  hardware (`mesh/rpcdemo_test.go`). The `shard` builtin (sprint #6) consumes the
  forwarder via `internal/agent/shard` — see `docs/ollama-sharding-builtin-plan.md`
  + `docs/libp2p-mesh-transport.md` + `docs/mesh-app-platform.md`.

### Cloudbox-pushed self-upgrade (`internal/agent/upgrade/`)

The daemon-side half of the "press button, fleet rolls" flow. Cloudbox initiates by POSTing an envelope to `<host>/admin/upgrade` through the matrix tunnel; the outpost downloads + atomically swaps its own binary + re-execs. The outpost decides what to do — cloudbox is a notifier, not a remote-control RPC.

- **`upgrade.Envelope`** — wire shape `{release_id, url, sha256, commit, min_from?}`. `Validate()` enforces required fields + https-only. `release_id` is opaque to outpost; used solely for dedup (`lastReleaseID` returns 200 Replay on duplicate POST — seeded from the ledger's newest `swap_done` entry at Worker construction so the guard survives the post-swap restart; a newer `rollback` entry clears the seed). The same-commit and `min_from` comparisons normalize both sides to 7-char shas (`shortCommit`), same as Probe — and `StateSnapshot.CurrentCommit` must be wired from `BuildInfo.ShortCommit()`, never `Short()` (which returns the version tag on release builds and can't match a sha; that mismatch plus the in-memory-only guard is what let the v0.7.0 fan-out re-apply on the canary and overwrite its `.previous` rollback copy).
- **`upgrade.Worker`** — singleton per daemon. `Apply(ctx, env)` runs the state machine (in-flight rejection 409 / replay 200 / disabled 403 / same-commit 304 / min-from 412 / accepted 202) under `mu`, then spawns the goroutine that does the actual work: StageFromURL (downloads + sha256-verifies) → Probe (`<candidate> version --json`, refused if commit mismatches envelope) → `retainPrevious` (hardlink-with-copy-fallback to `<binary>.previous` for rollback) → `os.Rename` (the atomic swap) → `restart` closure (wired to `core.ScheduleRestart`). Each phase emits one JSONL line to the ledger. The `State` closure re-reads FileConfig on every Apply so a just-flipped `auto_upgrade` takes effect immediately.
- **`upgrade.Ledger`** — JSONL appender at `<cacheDir>/outpost/upgrade.log`. One entry per phase (received, stage_failed, probe_failed, previous_unavailable, swap_done, rollback). `Tail(n)` reads the bounded newest-N for the `outpost upgrade history` CLI and the `outpost://upgrade-history` MCP resource. Append errors are logged-not-fatal — better to complete the upgrade than abort because we couldn't scribble a record.
- **`upgrade.MountRoute(rg, accessToken, worker)`** — gin handler factory. Constant-time bearer-token compare against `fc.AccessToken`. The factory pattern keeps `internal/agent` from importing `internal/agent/upgrade` (which would cycle through `agent.BuildInfo`): `agent.Deps.MountUpgradeRoute` is a closure threaded by `cmd/outpost/main.go` that calls into the upgrade package.
- **`upgrade.Rollback`** — single-shot swap of `<binary>.previous` back over the live binary. Probes the previous before swapping (refuses to swap a corrupted file). After rollback the `.previous` is gone; re-upgrade to climb forward again. Exposed via `outpost rollback` CLI + `outpost_rollback` MCP tool, both routed through the same `Worker.Rollback` so the dedup mutex blocks rollback while an upgrade is in flight.
- **`upgrade.Puller`** (`puller.go`) — the **pull trigger**, complementing the cloudbox-pushed path above. A goroutine (wired in `main.go` under the errgroup, guarded by `upgradeWorker != nil`) that, after an initial settle delay and then every ~10 min, GETs `<cloudbox>/api/v1/fleet/target?platform=<goos>_<goarch>` with `Bearer <access_token>`. On 200 it builds an **advisory** `Envelope` (`Force=false`) and hands it to `Worker.Apply`; 204 is a no-op. This is what lets a host that was asleep / offline when a release fanned out catch up on its next poll after the tunnel reconnects — **push reaches hosts online at fan-out time, pull reconciles the rest**. No new trust or policy: `Worker.Apply`'s `update_mode` gate (a `manual`/`never` host no-ops without `Force`) plus same-commit/replay checks make the poll a cheap no-op whenever the host is already current or has opted out of auto-upgrade. The cloudbox side returns the latest published release's artifact for the requested platform (the "target" is just the newest release).

- **`upgrade.GitHubSource`** (`github.go`) — the **direct-from-GitHub** resolver, the fallback upgrade authority for the two cases the cloudbox push/pull path structurally can't serve: an **unpaired** host (no `access_token`, so no `/api/v1/fleet/target` to poll) and the `outpost upgrade --direct` operator escape hatch on a paired host. `Resolve(ctx)` GETs `api.github.com/repos/<repo>/releases/latest`, picks the `outpost-<tag>-<goos>-<goarch>[.exe]` asset, reads the matching `.sha256` sidecar, dereferences the tag ref to its commit sha (handling annotated tags), and returns the **same `Envelope` shape** cloudbox's release webhook produces — so everything downstream (StageFromURL sha256 verify → Probe commit-match → RetainPrevious → atomic swap) is byte-for-byte the same path. The only thing that shifts is the artifact owner: GitHub Releases over HTTPS instead of cloudbox. Honors `$GITHUB_TOKEN`/`$GIT_TOKEN` to lift the 60-req/hr unauthenticated API limit. CLI wiring is in `cmd/outpost/upgrade.go`: `outpost upgrade` with **no** source flag defaults to `--direct` on an unpaired host and **refuses** on a paired host (directs the operator to the fleet, with `--direct` as the explicit override). Deliberately NOT wired into a background poller — paired hosts' automatic upgrades stay governed by the fleet (canary→fleet, `update_mode`, `min_from`), and an unpaired host self-upgrading silently could surprise an operator who pinned a build on purpose; direct resolution is always an explicit, interactive action.

Trust model: HTTPS-to-cloudbox + sha256-in-envelope + cloudbox-as-artifact-owner (or, for `--direct`, HTTPS-to-GitHub + sha256-from-sidecar + GitHub-Releases-as-artifact-owner). An `ArtifactVerifier` hook is reserved for future signed-manifest validation but defaults to the no-op probe — the daemon will refuse a candidate that doesn't self-report the envelope's commit, which is the load-bearing check today.

CLI surfaces: `outpost upgrade` (local-driven, --local PATH | --from URL), `outpost upgrade history`, `outpost rollback`, `outpost builtins set --auto-upgrade=on/off`. MCP tools: `outpost_rollback`, `outpost_upgrade_history`, plus `auto_upgrade` slot on `outpost_set_builtins`. MCP resource: `outpost://upgrade-history`. The upgrade surface only mounts on paired hosts — the worker construction in main.go is guarded by `fc.AccessToken != ""`, and the MCP tools check `s.upgrader != nil` before registering.

### Cluster join — k3s-agent + virtual-kubelet (`internal/agent/{runtime,vknode,userkube}`, `cmd/outpost-{vk,cni}`)

The cluster story is the newest and most cross-cutting subsystem; it has three independent halves that share a `FileConfig.Cluster.{enabled, runtimes, api_url, token, ca, node_name}` config block. `runtimes.agent` enables one real k3s agent and `runtimes.virtual` selects any combination of `vk-native`, `vk-podman`, and `vk-ollama`; all selected runtimes run concurrently, with at most one node per backend.

- **Half A — k3s-agent in a podman container (`internal/agent/runtime/`).** `runtime.Up(ctx, opts)` supervises a podman/docker container that hosts this outpost's kubelet + containerd. The container registers one agent node and is independent of any selected virtual nodes. Idempotent — repeated `Up` with the same name reattaches. `ErrPodmanNotFound` surfaces a clear install-Docker/Podman message. Enable it with `outpost builtins set --cluster-agent on`. Image is built once via `outpost cluster init` / `build-runtime` or pulled from a registry. See `docs/cluster-gpu.md` for the NVIDIA driver + container-toolkit prerequisites needed on Linux GPU hosts.
- **Half B — virtual-kubelet provider (`internal/agent/vknode/`).** Each selected virtual backend registers its own node, named `<node-name>-<backend>`, while sharing the registered physical host identity and cloud-issued credentials. Three layers — Layer 1: hand-rolled HTTP-over-local-socket client for the libpod REST API (deliberately avoids `containers/podman/v5/pkg/bindings` because it pulls in `containers/storage` (cgo) and would break cross-compile). Its `DialContext` comes from `localsock.DialFunc`, so it reaches a unix socket OR a Windows named pipe. Layer 2: `translate.go` converts `corev1.Pod` → libpod `SpecGenerator`, stamping `outpost.io/managed=true` + namespace/name/uid labels for reconciliation and `podman ps` legibility; Layer 3: `provider.go` / `node.go` implement virtual-kubelet's `PodLifecycleHandler` and `NodeProvider`. `cmd/outpost-vk/` is a standalone PoC runner. `userkube` consumes vknode's kubeconfig fetcher for the operator-facing rendering.
- **Half C — CNI plugin (`internal/agent/runtime/image/cni/`).** Phase-3 minimal CNI 0.4.0 plugin (~300 LOC) that kubelet execs per pod ADD/DEL. Builds a veth pair into a per-node Linux bridge (`cbox0`); cross-node pod reachability comes from `tailscaled --advertise-routes` installing peer pod CIDRs as kernel routes via `tailscale0`. IPAM state at `/var/lib/cloudbox/cni/ipam/<container-id>.ip`. Deliberately not a full Calico/Cilium replacement — NetworkPolicy is out of scope for Phase 3 MVP. The plugin lives under the runtime image's embed tree so `outpost cluster build-runtime` compiles it inside the multi-stage `golang:1.25-alpine` builder; no standalone host-side cross-compile is involved (the committed `script/linux-outpost/outpost-cni` binary was retired in the same commit that introduced build-runtime).

Supporting packages:
- **`internal/agent/userkube/`** — materializes a kubectl-ready kubeconfig from cloudbox to disk. Three callers: daemon-at-startup (when `fc.Cluster.Enabled`), admin UI "Refresh" button, and `outpost cluster kubeconfig` CLI (now defaults to writing the file, was stdout). Path resolution + `LastStatus` for the UI live here so all three stay in sync. Default target: `$OUTPOST_KUBECONFIG_PATH` → `$HOME/.kube/outpost.yaml`.
- **`internal/agent/peerhosts/`** — TTL-cached snapshot of paired hostnames from cloudbox's `/api/v1/ssh/hosts`. Consumed by the SSH server's `direct-tcpip` allowlist so `ssh -J peerA peerB` works between paired hosts without widening trust to arbitrary destinations. Falls back to "last good snapshot" on cloudbox failure rather than denying — the inner SSH OS-password handshake is still the load-bearing gate.

### Smaller standalone packages

- **`internal/agent/sshagent.go`** — per-session `ssh -A` (auth-agent forwarding) support. Creates a 0700 tempdir + Unix socket, pushes accepted connections back via `auth-agent@openssh.com` channels, stamps `SSH_AUTH_SOCK` into the runner env. Gated by `FileConfig.SSHAllowAgentForward`. Tempdir is torn down on session-channel end.
- **`internal/agent/provision.go`** — `/_periscope/*` per-app provisioning relay. App-side caller authenticates with its per-app `ProvisioningToken`; outpost re-signs with `fc.AccessToken` and forwards to cloudbox at `/api/hosts/<host>/apps/<name>/grants`. 503s when unpaired (no `CloudboxBase` or `AccessToken`).
- **`internal/agent/sysinfo/`** + **`internal/agent/osversion/`** — host capability + OS-version probes (pure stdlib, no `gopsutil`). Shipped in the `/apps` poll loop under `system` so cloudbox can render host details and (future) make placement decisions for CPU-heavy pods. Per-platform behind build tags. Includes GPU probes (NVIDIA VRAM).
- **`internal/agent/ycode/`** — detection-only probe for a side-by-side `ycode serve` (the agentic engine outpost delegates to for inference, podman, OTel, etc.). Follows ycode's own TUI convention: a running instance publishes `$HOME/.agents/ycode/manifest.json` + `server.token`. Outpost reads + health-checks; admin UI shows "Running" / "Install ycode" / "installed (not running)" based on `State`. **Outpost never spawns or restarts ycode** — the operator owns ycode's lifecycle (and the CLI flags it was started with, which outpost has no way to reproduce). When ycode isn't running, the UI tells the operator to run `ycode serve` themselves.
- **`outpost git …`** — pure-Go git client, implemented by the sibling library `github.com/qiangli/yoke/git` (umbrella mount `dhnt/coreutils`, sibling replace `../coreutils`; originally built here as `internal/agent/git` and extracted so ycode shares the same implementation). Verbs: clone, init, add, commit, status, log, diff, branch, checkout, push, pull, fetch, remote, show, merge, merge-base, rev-list, config, tag, reset, rm, ls-files, blame, grep, rev-parse. The load-bearing case is Windows-without-system-git: the library never shells out (even local-path remotes ride go-git's in-process server transport), `pull` is a hand-rolled fetch + fast-forward that preserves non-conflicting local changes, and diverged histories are an error by design. Conflict-resolution verbs (rebase, stash, cherry-pick, …) return clear pure-Go explanations with workaround hints — see `unimplementedGitVerbs` in `cmd/outpost/git.go`. HTTPS auth: `--username/--password`, else `$GITHUB_TOKEN` / `$GIT_TOKEN` oauth2-style. SSH auth: `--ssh-key [--ssh-key-pass]`. No MCP surface — classic `git` is CLI-only, so `outpost git` matches. Cobra wiring (incl. `outgit.CLIName = "outpost git"` for hint messages) in `cmd/outpost/git.go` + `cmd/outpost/git_verbs.go`; package internals documented in `coreutils/CLAUDE.md`.

## Conventions worth knowing

- "matrix-agent" and "outpost" refer to the same thing — older log messages say `matrix-agent:`. The portal-side namespace is "matrix"; the binary was renamed to "outpost" later.
- The portal contract for register lives at `POST <server>/api/register/exchange` and returns `{agent_name, server_addr, server_port, protocol, token, remote_port, access_token, client_only, auth_url}`. Any change to that response shape needs a coordinated portal change.
- `loopback-only` is load-bearing for the *main* (matrix-tunnel ingress) HTTP server: do not bind it to anything other than `127.0.0.1` — every code path assumes the matrix tunnel is the only ingress. The admin/agent-tool listener at `:17777` *can* be bound to LAN (operator override via `admin_addr`), and outpost warns + forces the auth gate on every request when it detects that.
- **Naming convention** (CLI / MCP / UI / file): the `agent.json` key is canonical. MCP arg names match it. CLI flags are kebab-case of the file key (`ssh_allow_local_forward` → `--ssh-allow-local-forward`). UI labels stay human-readable but each row shows the file key as a small monospace `.key-hint` badge. Historical short-form flags (e.g. `--ssh-local-fwd`) survive as deprecated aliases via `cobra.Flag.MarkDeprecated`. CLI subcommand verbs (`add`, `rm`, `list`) deliberately stay Unix-conventional and don't mirror MCP's `upsert/delete/list` — the audiences differ.
- New configuration features land in `admincore` first, with HTTP / MCP / CLI wrappers added in lockstep. A new operation isn't done until all four surfaces (file key, REST handler, MCP tool, CLI subcommand) reach the same admincore method. `docs/settings.md` is the place where the operator-visible side of that work gets documented.
- The pre-MCP `outpost outbound login/logout/list/add/connect/disconnect/rm` family uses session-cookie auth (its own `adminClient` in `cmd/outpost/outbound.go`); the newer subcommands (`apps`, `builtins`, `config`, `outbound suggest`, `cluster set/clear`, `status`, `restart`, `unpair`, `mcp rotate-token`) all go through `dialMCP()` and the bearer token. When adding a new CLI subcommand, default to the MCP path — it doesn't need a `login` dance and reuses the same `admincore` validation.

This repo has shapeware: run `bashy --bashsharp shapeware/index.bsh`
