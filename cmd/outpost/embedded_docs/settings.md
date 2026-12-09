# Outpost settings reference

This is the canonical inventory of every persistable setting in
outpost — where it lives, how to read it, how to write it, and what
takes effect when.

Every setting has at most four surfaces:

- **File**: `~/.config/matrix/agent.json` on every platform
  (XDG-style; mode 0600, auto-generated on first boot). Honors
  `$XDG_CONFIG_HOME` when set. On Windows this resolves to
  `C:\Users\<user>\.config\matrix\agent.json`. Cache files live under
  `~/.cache/outpost/` with the same convention (`$XDG_CACHE_HOME`
  honored). Older installs that wrote agent.json under
  `~/Library/Application Support/matrix/` (macOS) or `%AppData%\matrix\`
  (Windows) are auto-migrated on the next `outpost start`; the older
  copy is renamed to `*.bak.<ts>` so nothing is silently lost.
- **CLI**: a `outpost <verb> [...]` invocation (cobra subcommand or
  flag on `outpost start` / `outpost register`).
- **UI**: a field or toggle in the local admin SPA at
  `http://127.0.0.1:17777`.
- **MCP**: a tool name on the MCP server at `/mcp/*` of the same
  listener. Driven by agent tools (Claude Code, Windsurf, …) via
  `.mcp.json`.

## Precedence

For settings that double as boot-time arguments, the precedence in
`outpost start` is:

```
CLI flag  >  env var  >  agent.json  >  hardcoded default
```

This is deliberate. `conf.Load()` no longer bakes hardcoded defaults
into env-empty fields — that would mask file lookups. The
package-level defaults live in `internal/agent/conf/conf.go` (the
`Default*` constants) and are applied last.

## Side-effect classes

- **Restart**: the daemon re-execs to bring the change live. UI shows
  "Restarting…" and the CLI prints "Restarting outpost — poll
  `outpost status`". On a fresh, unpaired host (no AgentName) the
  restart is skipped — nothing is mounted yet.
- **Live**: change takes effect on the next request, no restart
  needed. Custom apps and outbound mounts are live-mutable.
- **Boot-only**: change persists but only takes effect on the next
  `outpost start`. The matrix-tunnel pairing fields and network
  binds are boot-only (the tunnel client is built once at boot).

## Naming convention

The file key is the canonical name. The other surfaces follow:

- **File** (`agent.json`): `snake_case`, e.g. `ssh_allow_local_forward`.
- **MCP** tool arg: identical to the file key.
- **CLI** flag: kebab-case of the file key, e.g.
  `--ssh-allow-local-forward`. A few historical short spellings
  (e.g. `--ssh-local-fwd`) survive as deprecated aliases that print
  a one-line warning.
- **UI** label: human English with the canonical file key shown as
  a small subtext code-block so an operator can match concepts up
  visually when moving between surfaces.

CLI subcommand verbs (`add`, `rm`, `list`) intentionally stay
Unix-conventional. MCP tool names use database-style verbs
(`outpost_upsert_app`, `outpost_delete_app`). Both are fine — the
audiences differ — and the mapping is one-to-one.

## Inventory

### Session proof

| Field | File key | CLI | Effect |
|---|---|---|---|
| Require machine-issued proof for tunnel shell, clipboard and SSH | `strict_mode` (default `false`) | `outpost strict on\|off\|status` | Live |

After a successful OS-password check, `/auth` returns a short-lived `session_proof`. A client passes it in `X-Outpost-Session-Proof` along with its signed-in identity. Strict mode checks both on the machine. Without strict mode, missing proof is logged and existing access continues. If strict mode refuses a session, sign in again with the machine's OS password.

### Pairing identity (portal-controlled)

| Field | File key | CLI | UI | MCP | Effect |
|---|---|---|---|---|---|
| Agent name | `agent_name` | `register --name` (alias: `outpost pair`) | Pair tab | `outpost_pair` | Restart |
| Portal server | `server_addr` / `server_port` / `protocol` | `register --server`, `$MATRIX_SERVER_ADDR`, `$MATRIX_SERVER_PORT`, `$MATRIX_PROTOCOL` | Pair tab (display only) | `outpost_pair` | Restart |
| Tunnel token | `token` | (portal-issued; never user-input) | `has_token` flag only | (never exposed) | Restart |
| Cloudbox access token | `access_token` | (portal-issued) | `has_token` flag only | (never exposed) | Restart |
| Remote port | `remote_port` | (portal-issued; `$MATRIX_REMOTE_PORT` override) | display | (never exposed) | Restart |
| External auth URL | `auth_url` | `register --auth-url`, `$MATRIX_AUTH_URL` | Pair tab | `outpost_pair` | Restart |
| Client-only mode | `client_only` | `register --client-only` | Pair tab (display only — re-pair to change) | `outpost_pair` | Restart |

Pairing always goes through `portal.Exchange` (cloudbox issues
`token` + `access_token` + `remote_port`). `register` and
`outpost_pair` are the same code path; `register` runs daemon-less
so installer scripts can provision before `start`. The exchange
request body includes an optional `machine_id` (a SHA-256 digest of
the OS machine identifier) so the server can recognise the same machine
across re-pairs.

### Pair once with cloudbox (identity only) + satellite attachments

| Field | File key | CLI | UI | MCP | Effect |
|---|---|---|---|---|---|
| Cloudbox identity | `cloudbox.{portal_url,host,token,scopes,owner_email,paired_at}` | `register --code` against the master | `cloudbox` in `GET /api/config` (token as `has_token`) | `outpost_pair` (`identity_only: true`) | Live (no tunnel, no restart) |
| Satellite attachments | `attachments[].{satellite_id,name,endpoint,host,token,scopes,attached_at,tunnel}` | `outpost satellite {list,attach,detach}` | `attachments` in `GET /api/config` (tokens as `has_token`, registration as `tunnel`) | `outpost_satellite_{list,attach,detach}` | Restart (attach/detach) |

`register` first POSTs `/api/v1/hosts/pair` (yoke
`docs/cloudbox-members-attach-wire.md` §3). The cloudbox master answers
with a host token and `tunnel: false`: the record lands in `cloudbox` and
**nothing else changes** — no tunnel, no restart, the top-level pairing
fields above untouched — so a host paired only this way runs like an
unpaired host plus its account record. A server without that route (a
satellite or standalone server, 404) is paired over the legacy
`/api/register/exchange` after explicit owner consent: that redemption
makes the account which minted the code this host's **owner**, so
`register` prints it and asks y/N (interactive) or requires
`--as-owner-node` (non-interactive `--code` / `--no-input` runs).
`tunnel: true` is refused (a
different contract). One pairing per master: pairing the same master
under a second host name is refused until `outpost unpair`.

`attachments[]` is a separate list so attaching to a satellite never
overwrites `cloudbox` or the top-level pairing.

**Attach to a satellite** (wire contract §4) — no satellite pairing code,
the host's one `cloudbox` pairing is the credential:

```
outpost satellite list [--json]                  # GET /api/v1/satellites (host token): rows with `attached`
outpost satellite attach ID|NAME [--dry-run] [--json] [--migrate]
outpost satellite detach [ID|NAME] [--dry-run] [--json]
```

`attach` asks the master for an attach token (`POST
/api/v1/satellites/:id/attach`), redeems it at the satellite (`POST
/api/v1/hosts/attach`) and stores the satellite host token plus the
satellite's `registration` (the `/api/register/exchange` tunnel fields) as
`attachments[0]`. The daemon restarts and, at boot, overlays that
registration onto the top-level pairing fields **in memory only** — the one
tunnel client dials the satellite and publishes the local apps exactly as
a legacy pairing does; `agent.json` keeps the attachment in `attachments`
(the overlay is stripped on every save). One attachment per host: a
second satellite is `409 attached_elsewhere` (checked locally and by the
master) until `detach`; re-attaching to the same satellite refreshes the
credential. `detach` sends `DELETE /api/v1/hosts/self` to the satellite
(best effort; the master revokes within 60 s anyway) and `DELETE
/api/v1/satellites/:id/attach` to the master, drops the attachment and
restarts to stop the tunnel. Agents use the same verbs as `bashy outpost
satellite …`; with no daemon running they edit `agent.json` directly.

**Migrating to an attachment** (one step, no satellite pairing code):

- *Satellite-paired host* (top-level `agent_name`/`access_token` from a
  satellite code): pair with the master once (`outpost register --code`),
  then `outpost satellite attach ID --migrate` — the attachment replaces the
  legacy pairing. Without `--migrate` attach refuses, and until migrated
  the legacy pairing keeps working unchanged (it wins over an attachment).
- *outpost-profile instance* (the deprecated multi-daemon workaround): run
  `outpost satellite attach ID` on the host's main daemon, then remove the
  profile; `bashy llm share --satellite NAME` resolves the attachment first.

**Share a published app:** `outpost apps share APP --circle family` adds one
audience rule. Use repeatable `--circle`, `--group`, and `--email` flags to
combine audiences in that rule. An active mutual member must match one of the
specified circles (if any) and one of the specified groups or emails (if any).
Use `outpost apps shares [APP]` to see the app, circles, groups, emails, and
rule ID. Remove a rule with `outpost apps unshare SHARE_ID`. The same commands
are available through `bashy outpost apps …`. All three accept `--json`, and
share and unshare accept `--dry-run`. They use the first attachment's endpoint
and host token when attached, otherwise the legacy pairing's portal and access
token. A cloudbox pairing alone is an identity record and cannot publish or
share an app.

To clear a pairing: `outpost unpair --yes` (CLI; `--dry-run` shows the
request, `--json` for machines; edits `agent.json` directly when no
daemon runs), the equivalent MCP tool, or wipe `agent.json` by hand.
Unpair first sends `DELETE /api/v1/hosts/self` with the `cloudbox` host
token (a `401` counts as done; any other failure keeps the identity), then
clears `cloudbox`, `attachments` and the tunnel pairing (the master's
delete also detaches every satellite).

### Built-in routes (boot-time-bound)

| Field | File key | CLI | UI | MCP | Effect |
|---|---|---|---|---|---|
| Shell | `shell_enabled` | `builtins set --shell` | Inbound > Built-ins | `outpost_set_builtins` | Restart |
| Desktop (VNC) | `desktop_enabled` | `builtins set --desktop` | Inbound > Built-ins | `outpost_set_builtins` | Restart |
| Clipboard | `clipboard_enabled` | `builtins set --clipboard` | Inbound > Built-ins | `outpost_set_builtins` | Restart |
| SSH | `ssh_enabled` | `builtins set --ssh` | Inbound > Built-ins | `outpost_set_builtins` | Restart |
| SSH `-L` local-fwd | `ssh_allow_local_forward` | `builtins set --ssh-allow-local-forward` (alias: `--ssh-local-fwd`) | Inbound > Built-ins | `outpost_set_builtins` | Restart |
| SSH `-R` remote-fwd | `ssh_allow_remote_forward` | `builtins set --ssh-allow-remote-forward` (alias: `--ssh-remote-fwd`) | Pair tab > Advanced | `outpost_set_builtins` | Restart |
| SSH `-A` agent-fwd | `ssh_allow_agent_forward` | `builtins set --ssh-allow-agent-forward` (alias: `--ssh-agent-fwd`) | Pair tab > Advanced | `outpost_set_builtins` | Restart |
| SSH forward-sockets allowlist | `ssh_forward_sockets` | `builtins set --ssh-forward-socket /path ...` | Pair tab > Advanced | `outpost_set_builtins` | Restart |
| SFTP subsystem | `sftp_enabled` | `builtins set --sftp` | Inbound > Built-ins | `outpost_set_builtins` | Restart |
| Warm desired set (persisted) | `warm_desired` | — (managed by `/admin/warm`) | — | — | Live |
| Service unit desired state | unit YAML `enabled` | `builtins set --service NAME=on\|off` | Inbound > Services | `outpost_set_builtins` (`services`) | Live |
| Service unit declaration override | unit YAML (any field) | `builtins set --service-set NAME.PATH=V` | Inbound > Services | `outpost_set_builtins` (`service_settings`) | Live |
| Service trusted-identity HMAC keys | `service_sso` (daemon-internal) | — (minted on first publication) | presence only | presence only | Live |
| Cluster join | `cluster.enabled` | `builtins set --cluster` | Inbound > Cluster | `outpost_set_builtins` | Restart |
| Digital Ocean support (cloud venue) | `cloud_do_enabled` | `builtins set --cloud-do` | Inbound > Cloud | `outpost_set_builtins` | Restart |
| Digital Ocean API token | `cloud_do_token` | `builtins set --cloud-do-token` | Inbound > Cloud | `outpost_set_builtins` | Restart |
| Cloudbox-pushed self-upgrade | — (always applies; no flag or config key) | — | Inbound > Built-ins | — | Always |
| Auto-rollback watchdog (always on, no flag) | — (no config key; the supervisor always reverts an unconfirmed upgrade) | — | Inbound > Built-ins | — | Always |

All built-in route toggles default to ON when the JSON key is absent (old
configs) so an upgrade doesn't silently disable features. The remaining
`agent.json` opt-in is `cluster.enabled` (hands a remote control plane the
right to schedule workloads here).

Because the route keys are default-ON, "off" is only representable as an
explicit `false` on disk — they are pointer-bools so an opt-out is written
literally and survives every later config write. Do not "simplify" them to
plain `bool`: with `omitempty` a false marshals to absent, and the next
load would read absent as the default and turn the route back on.

**Service units are not built-in toggles and do not follow that rule.** A
unit's `enabled` is a declaration field, and a seeded unit ships
`enabled: false`: a service runs because someone asked for it. See
"Service units" below.

Nine things used to be rows in the table above and are **service units**
now, each with a `provider: internal` declaration whose capability lives
inside the daemon: the File Browser (`outpost.files`), the raw podman
passthrough (`outpost.podman`), the filtered container sandbox
(`outpost.sandbox`), the Ollama proxy (`outpost.ollama`) and its pool
participation (`outpost.ollama-pool`), the considerate warm plane
(`outpost.warm`), the model-sharding plane (`outpost.shard`), the same-LAN
direct-inference listener (`outpost.lan-inference`), the observability
and ycode surfaces (`outpost.otel`, `outpost.ycode`), and the LAN sshd
(`outpost.sshd`). Switch one with
`builtins set --service NAME=on|off`, configure it with
`--service-set NAME.settings.KEY=VALUE`, and read its state from
`outpost services`. Their `agent.json` keys — `files_*`, `podman_enabled`,
`sandbox_*`, `ollama_enabled`, `ollama_pool_enabled`, `warm_serving_enabled`,
`warm_budget_frac`, `lan_inference_*`, `otel_*`, `ycode_*`, `ssh_listen_addr`
and the whole `shard` block — are **removed outright, with no compatibility
reader**: a
stale config carrying them parses cleanly and forgets them, so a host
cannot keep a second invisible copy of a port, a budget or a posture that
nothing honours. See "In-process capabilities" below for each unit's
settings.

### Service units

Every long-lived daemon on the host is a **service unit**: one YAML
declaration, read from fleet's registry rings — the compiled-in built-in
seeds, the shared dirs on `$BASHY_SERVICES_PATH`, then the host-local
overrides. Three programs divide the work, on the unix inetd/systemd split:

| Role | Unix analogue | Command |
|---|---|---|
| Unit definitions and per-unit verbs | unit files + `systemctl` | `bashy service` |
| Service monitor — keeps enabled units up | `inetd` | `bashy supervisord` |
| Init — keeps the daemon and the monitor up | `systemd` | `outpost supervisord` |

The outpost **daemon** is none of those. It neither starts nor polls a
service. It does exactly two things with units:

1. **Publishes what they declare.** A unit's `expose.app` becomes a
   matrix-tunnel app route (`/matrix/h/<host>/app/<name>/`) and each
   `expose.mesh` entry becomes a mesh service name — while the monitor
   reports the unit `active` or `degraded`, and **withdrawn otherwise**. A
   disabled, failed, starting or stopping unit is not advertised. (The
   previous per-service poller registered a route once at boot and never
   withdrew it, so a service that died stayed advertised until the daemon
   restarted.)
2. **Hosts in-process capabilities.** A unit with `provider: internal` and
   `owner: outpost` names a capability registered inside the daemon
   (`capability: outpost.<id>`). It has no child process and no pid; its
   `enabled` bit is the only switch, and there is no feature flag beside it.

#### Controlling a unit

Desired state is one generic field on every surface — there are no
per-service toggles, so a third-party daemon an operator declared this
morning is controlled the same way a seeded built-in is:

```bash
outpost builtins set --service meet=on                     # desired state
outpost builtins set --service-set loom.ports.0.port=31900 # declaration override
outpost services                                           # what is declared, wanted, running, published
bashy service enable meet                                  # the identical write
bashy service show meet --yaml                             # the declaration
bashy service logs meet -f                                 # the unit's own log
```

`outpost builtins set --service` and `bashy service enable` are **one
write**, not two paths that have to agree: fleet's registry is a Go library,
so the daemon writes the same sparse local overlay through the same
validation — including the port-conflict check, which refuses to enable a
unit whose listener another enabled unit holds and names the holder.

**It applies live.** The monitor reconciles the process and the daemon
republishes; `restart_pending` is false and the response says
`services_applied`. Only a boot-only `agent.json` toggle still asks for a
restart.

**Naming a port is not asking for a service.** An override
(`--service-set`) and a desired-state write (`--service`) are different
fields, and nothing in the former can reach `enabled`. This replaces a
hazard the old shape had: `loom_port` sat beside `loom` under an "absent
means on" rule, so setting only the port silently started a git forge and
published it on the mesh as `git`.

#### Reading state

`outpost services`, `GET /api/services` and the `outpost://services` MCP
resource all render the same join: the declaration, its desired state, and
the monitor's structured state — `inactive`, `starting`, `active`,
`degraded`, `failed` or `stopping`, with pid, restart count, health verdict,
declared ports and what outpost currently publishes. Structured states
replace grepping a service's text output.

When the monitor cannot be answered, `monitor_reachable` is false and the
surfaces say so rather than presenting the last values as live truth. An
enabled unit keeps its exposure in that window and reports `degraded`:
withdrawing a healthy host's routes because a status call failed would be
worse than the failed call. A **disabled** unit is withdrawn regardless,
since that fact is read from the local declaration.

#### Trusted cloud identity

A unit whose `expose.app` sets `trust_cloud_identity: true` is asking for
the signed-header SSO contract. The declaration never holds the key — a
unit's `secrets` are vault *references* — so outpost mints a 32-byte HMAC
key the first time it publishes that app route, keyed by route name in the
daemon-internal `service_sso` map, and persists it: a fresh key on every
boot would silently invalidate every signature the upstream had learned.
Cloud requests then arrive with `Remote-User` / `Remote-Email` /
`X-Periscope-Role` plus `X-Outpost-Identity-Ts` and
`X-Outpost-Identity-Sig`, which the upstream verifies. A unit that asks for
the contract and cannot get a key is **refused**, not published with a
blank signature. Reads report presence only (`service_secrets`).

#### Custom units

An extra long-running program is a unit like any other. The retired
`supervised` array in `agent.json` had no health check, no start limit and
no exposure; a unit has all three:

```yaml
name: qa-poller
kind: service
exec: [bashy, qa-poller.sh]
workdir: /qa
restart:
  policy: always
  backoff: {min: 1s, max: 30s, healthy_after: 30s}
  start_limit: {burst: 5, interval: 5m}
enabled: true
```

`bashy service add -f qa-poller.yaml` declares it; `bashy supervisord`
runs it; `outpost supervisord` keeps that monitor running, so it survives a
reboot on every platform.

#### Wrapped external tools

The tools outpost used to launch itself — the Zot OCI registry, the
SeaweedFS S3 gateway, the Kopia backup repo server, the Gitea `act_runner`
CI executor — are units now. There is no `zot_enabled`, `seaweedfs_enabled`,
`kopia_enabled` or `actrunner_*` key in `agent.json` any more, no
`builtins set --zot`, no `outpost_set_builtins` arg: the unit's `enabled`
bit is the only switch, and the mesh name comes from its `expose.mesh`
rather than from a line of Go per tool.

| Tool | Unit | Provider | Published as |
|---|---|---|---|
| Zot (OCI registry: images + Ollama models) | `zot` | process (`bashy zot serve`) | mesh `registry` |
| SeaweedFS (object/blob store, S3 gateway) | `seaweedfs` | process (`bashy seaweedfs serve`) | mesh `s3` |
| Kopia (snapshot-backup repo server) | `kopia` | process (`bashy kopia serve`) | mesh `backup` |
| Headlamp loopback forward | `headlamp` | process (`kubectl port-forward`) | mesh `headlamp` |
| Gitea act_runner (CI executor) | `actrunner` | **internal** (`outpost.actrunner`) | nothing — it dials OUT |

Three things improved by the move, and they are the reason it is not just
tidying:

- **A failed tool stops being advertised.** The old boot code exposed a mesh
  name once and never withdrew it; a unit's exposure follows its state.
- **A failed fetch is retried.** `zot.Start` returning an error used to log
  a warning and give up until the next daemon restart. A unit has
  `restart.policy`, bounded backoff and a start limit.
- **A port override moves one value.** The port lives in the declaration,
  which is also what outpost proxies to, so there is no second copy in
  `agent.json` to drift.

Version pins and binary provisioning did not move: they are the wrapped
tool's own (`binmgr` resolves and sha256-verifies the release named by
`yoke/external/<tool>`), reachable either through the `bashy <tool>` front
door a process unit execs or through a unit's own `download:` pin.

### In-process capabilities

A `provider: internal` unit owned by `outpost` names a capability
registered inside the daemon. It has **no child process and no pid**
(`service.Status.PID` stays 0, by contract — wrapping one in a fake
executable so the monitor could spawn it would make the status lie), its
`enabled` bit is the only switch, and everything it can be configured with
is `settings` on its declaration.

The bar for being a capability rather than a process unit is narrow:
activation must need something only this process can do. Zot, SeaweedFS,
Kopia and the Headlamp forward do not clear it — a command, a port and a
data dir is exactly what `provider: process` expresses. These twelve do,
each for a stated reason:

| Capability | What it publishes | Why it is in-process | `settings` |
|---|---|---|---|
| `outpost.files` | app `files` (require_login, index `/`) | the embedded File Browser handler is compiled into this binary; there is no command to exec | `scope` (confined root; empty = the OS user's home), `allow_write` (flips create/upload/modify/rename/delete together; default off = read-only + download-only) |
| `outpost.podman` | app `podman` (role admin, require_login) | the libpod socket is **detected** here and is platform-dependent — a Windows podman answers on a named pipe, so a declared path would be wrong on the next host | `socket` (override for a non-standard endpoint; empty = detect), `autostart_machine` (default off; when true and no socket is up, starts the existing podman machine in the background with backoff while resting `unavailable` — never runs `podman machine init`), `ready_tcp` (optional `host:port` inside/forwarded from the machine that must also answer before the unit reports active) |
| `outpost.sandbox` | app `sandbox` (require_login) + `sandbox` capability descriptor + `/_pool/capacity` | same socket, but the proxy is wrapped by an in-process filter and an in-flight counter, and an image prewarmer runs beside it | `max_memory_mb`, `cpus`, `pids_limit`, `max_containers`, `allowed_images`, `scratch_dir`, `prewarm_images`, `socket` |
| `outpost.ollama` | app `ollama` (role admin) + `llm` capability descriptor + `/_pool/capacity` | the daemon URL is detected here (it may be the operator's, bashy's or ycode's), and the mount carries a proxy wrap and an intercept | `url` (override; empty = detect, else `$OLLAMA_HOST`) |
| `outpost.ollama-pool` | nothing — it pushes OUT to cloudbox | the push must report the **same** in-flight counter the proxy's capacity probe serves, or the two disagree | — (`requires:` the ollama unit) |
| `outpost.warm` | nothing — it drives model residency | it loads and unloads models in the local daemon off a load sensor shared with cluster placement | `budget_frac` (fraction of usable memory for warm preload; `(0,1]`, default 0.33) |
| `outpost.shard` | mesh model-store service for peer provisioning | it rides this process's libp2p forwarder, peer plane and mesh peer id | `role` (`auto`/`leader`/`worker`), `peers`, `node_bytes`, `server_bin`, `worker_bin`, `ollama_url` (override; empty = the ollama unit's target, else the host daemon or bashy's engine) |
| `outpost.lan-inference` | a LAN-bound listener on its declared port | an in-process reverse proxy; the port is declared so fleet checks it for conflicts | `target` (upstream; empty = the ollama unit's target, else `127.0.0.1:11434`); the port comes from `ports` |
| `outpost.otel` | apps `otel-prometheus`, `otel-logs`, `otel-alerts`, `otel-traces`, `otel-dashboard` | the proxy URL and its bearer come from ycode's own manifest, and each surface needs a bearer-injecting proxy wrap | `pool` (allow cloudbox to federate queries / fan out alert rules; default on) |
| `outpost.ycode` | apps `ycode`, `ycode-canvas`, `ycode-classic` | same manifest-detected proxy and bearer injection | `share` (which surfaces to publish: a list, `all`, or empty = the catalog's default-on set), `require_login` (cloudbox OS-password elevation; default off) |
| `outpost.actrunner` | nothing — it dials OUT to the forge | see below | see the table below |
| `outpost.sshd` | a LAN-bound listener on its declared port (see below) | the listener socket is accepted by this process; there is no command to supervise | `port` fallback when `ports` names none (default 2222 — the port normally comes from `ports`), `authorized_keys` (override for the `<config-dir>/sshd_authorized_keys` default), `mdns` (advertise the lan-ssh endpoint; default on) |

Every one of them **refuses activation with the reason** when its backend
is missing — an undetected podman socket, a stopped Ollama, an unreachable
ycode proxy, a host with no mesh — and the unit then reports `failed` on
`outpost services` with that reason. The retired boot code logged one line
and carried on, which left an enabled feature looking fine while it served
nothing.

They also **withdraw their routes when the backend goes away**: each
capability's health check re-probes (socket connect, `/api/tags`, the ycode
manifest), and a failing one is cycled, so the unit stops reporting active
and the exposure reconciler unpublishes. Boot-time detection could only
ever decide once.

```bash
outpost builtins set --service files=on \
  --service-set files.settings.allow_write=true \
  --service-set files.settings.scope=/srv/shared
outpost builtins set --service ollama=on --service ollama-pool=on
outpost builtins set --service warm=on --service-set warm.settings.budget_frac=0.5
outpost builtins set --service ycode=on --service-set ycode.settings.share=all
outpost services                     # declared, wanted, running, published
```

#### `outpost.actrunner` in detail

act_runner needed the most explaining, because three of its inputs are not
declarable:

- `act_runner register` is a **provisioning handshake** (instance + token +
  labels) that must succeed, and be retried, before the daemon can run at
  all. A unit declaration has no pre-start hook to put it in — see the
  contract note below.
- The forge URL defaults to the **loom unit's own declared listener**, and
  the sandbox executor's `DOCKER_HOST` is resolved from `bashy podman
  machine inspect`. Both are facts about this host, not about the unit.
- Its job environment carries the operator's **vault** secrets, so a CI
  deploy step inherits `GITHUB_TOKEN` without a per-repo secret.

Everything decidable stays in the declaration:

| Declaration | Meaning | Default |
|---|---|---|
| `settings.instance` | forge base URL the runner registers against | the `loom` unit's loopback listener, while that unit is enabled |
| `settings.forge_unit` | which unit supplies that default | `loom` |
| `secrets[].env = ACTRUNNER_TOKEN` | registration token, from the vault | — (required on first run) |
| `settings.token` | the same token inline — plaintext in the registry, so prefer the vault reference | — |
| `settings.labels` | executor labels | `host:host` (the host build lane) |
| `settings.sandbox` | also offer the tier-3 `sandbox` container executor | off |
| `settings.sandbox_image` | OCI image for that executor | a node image with git+node+bash |
| `settings.docker_host` | `DOCKER_HOST` for that executor | auto-resolved from `bashy podman` |
| `settings.data_dir` | runner state (`.runner`, config) | `<cache>/act_runner` — the path the pre-unit code used, so an existing runner keeps its identity |
| `settings.version` | act_runner release | the pinned default in `yoke/external/actrunner` |
| `settings.name` | runner name | the hostname |

An enabled unit that can resolve neither an instance nor a token is
**refused** with the reason, and the unit reports `failed`. The retired boot
block logged "skipping" and returned, which left an enabled service looking
fine while nothing ran.

#### `outpost.sshd` in detail

The LAN sshd is the user-space replacement for OpenSSH on outpost hosts:
the same in-process SSH server (shell, exec, SFTP/scp, port forwarding)
on a plain TCP port bound to all interfaces, with the same persistent
host key as every other outpost SSH surface. The unit is **enabled by
default** (declared port 2222) and is started, stopped and
health-checked by the service reconciler, so it survives logout and
reboot with the daemon; `outpost sshd` stays as the foreground bootstrap
for unpaired machines.

Authentication accepts the OS password (as before) **and** public keys
from `<config-dir>/sshd_authorized_keys` (OpenSSH format; keys
authenticate the daemon OS account only). Manage it without hand-editing
dotfiles — changes take effect immediately, no restart:

```bash
ssh-keygen -y -f ~/.ssh/id_ed25519 | outpost ssh authorize add -
outpost ssh authorize ls                    # fingerprints only
outpost ssh authorize rm SHA256:...
```

A stock OpenSSH client then works BatchMode-style with no password:

```bash
ssh -i key -p 2222 user@host CMD
```

On Windows the unit installs its own inbound allow rule (`outpost
sshd`, scoped to the outpost program: Private+Domain always, plus Public
restricted to the local subnet while the active profile is Public),
removed on unit disable. Without admin rights the rule cannot be
installed and the unit reports **degraded** with the exact reason instead
of silently being unreachable. When active, the unit advertises its
lan-ssh endpoint over mDNS by default, so `outpost scan` and `outpost
ssh <name>` find it without `discovery_enabled`.

```bash
outpost builtins set --service sshd=on \
  --service-set sshd.ports.0.port=2222
outpost builtins set --service-set sshd.settings.authorized_keys=/srv/keys/team_keys
outpost services                     # sshd active on lan:2222
```

#### Contract notes for the unit seeds

The declarations themselves live in fleet's embedded seeds (yoke), not here —
outpost ships no unit YAML, with one exception (`outpost.sshd`, below).
Two things in that contract are outpost's half:

1. **Capability ids.** The daemon registers exactly these, and a seed must
   name one of them in `capability:` or it binds to nothing and reports
   "capability is not registered":

   `outpost.files`, `outpost.podman`, `outpost.sandbox`, `outpost.ollama`,
   `outpost.ollama-pool`, `outpost.warm`, `outpost.shard`,
   `outpost.lan-inference`, `outpost.otel`, `outpost.ycode`,
   `outpost.actrunner`, `outpost.sshd`.

   (`outpost.sshd` is the exception to "the declarations live in yoke":
   its seed cannot come from the embedded baseline, so outpost ensures
   the declaration itself in the host-local ring — enabled by default on
   port 2222, missing-only, never touching an operator's disable or
   custom port.)

   The id is the contract; the unit **name** is the operator's, so nothing
   in outpost keys off it. `outpost services` lists each unit's capability
   next to its state.
2. **A provisioning (pre-start) hook is missing from the schema.** A unit
   can declare `exec`, `download`, `health` and `restart`, but not "run
   this once, successfully, before the service may start". That gap is the
   whole reason act_runner is an in-process capability rather than
   `exec: [bashy, act-runner, daemon, …]`. If fleet grows a pre-start verb,
   act_runner becomes a process unit and this capability goes away.
3. **Two daemon decisions read declared desired state.** The libp2p mesh
   and the peer plane are not units (they are core daemon functions), but
   sharding rides both — so at boot the daemon asks the registry whether any
   **enabled** unit declares `outpost.shard`, and brings them up if one
   does. That is one read of the declarations, keyed off the capability id;
   it replaces the retired `ShardOn()` cascade over `agent.json`.

### Headlamp operating UI (peer DKS plane)

Headlamp (the Kubernetes cluster operating UI) is **not** an outpost toggle.
It is installed into a peer-hosted DKS control plane by the appstore
built-in (`outpost bundle install headlamp`), and the loopback
port-forward that makes it reachable is a **service unit** — a command, a
port and a mesh name, which is exactly what `provider: process` expresses:

```yaml
name: headlamp
kind: service
exec: [kubectl, --kubeconfig, "{settings.kubeconfig}", port-forward,
       --address, 127.0.0.1, -n, headlamp, svc/headlamp, "{port}:80"]
ports: [{name: http, port: 18466}]
health: {tcp: true}
expose: {mesh: [{name: headlamp}]}
enabled: false
```

`internal/agent/headlamp` remains the source of truth for the manifest, its
security posture and the forward's argv (`ForwardArgs`, which pins the
forward to loopback — `ValidateListenAddr` rejects anything else). The
retired `headlamp_enabled` / `headlamp_port` keys only ever persisted a
preference: no daemon code read them, so nothing deployed or forwarded
anything. See `docs/peer-dks-headlamp.md` for the complete security model,
auth boundary and verification procedure.

### Same-LAN direct inference (LAN-trust)

The `outpost.lan-inference` unit binds a **LAN-reachable** listener on
`0.0.0.0:<declared port>` (default `11436`, kept distinct from the
inference server's own `11434`, bashy's own `11435` Ollama engine and the
`24556` llm door) that reverse-proxies the OpenAI `/v1/*` and Ollama
`/api/*` surface to the local inference server at `127.0.0.1:11434`
(Ollama, or — when a shard is active — the shard leader's llama-server,
which also serves the OpenAI `/v1` API on 11434). `settings.target`
overrides the upstream.

A caller on the same LAN can then reach this host's LLM **directly**,
bypassing the cloudbox relay for lower latency. The LLM-pool unit
advertises the endpoint to cloudbox in its registry push as `lan_endpoint`
(`http://<primary-private-LAN-IPv4>:<port>/v1`) — read from the listener's
**bound** port, so a unit that is not serving advertises nothing and
cloudbox never hands out a dead URL.

The port lives in the declaration (`ports: [{port: 11436, bind: lan}]`),
which is the material gain over the retired `lan_inference_port` key:
fleet checks it against every other enabled unit's listeners and refuses
an enable that would collide, naming the holder.

**This is a LAN-TRUST endpoint. It is NOT authenticated per-request.**
Enabling the unit means the operator acknowledges their LAN is trusted —
anyone who can reach the port can use the local inference server.
Untrusted or shared/org networks leave the unit **disabled** and use the
Bearer-authed cloudbox `/v1` gateway instead (which authenticates every
request). A bind failure is an activation **refusal** with the address in
it: the unit reports `failed` rather than the daemon logging once and
carrying on.

### Warm serving (adaptive, considerate, always-on)

The `outpost.warm` unit runs the
considerate warm-serving plane: the outpost keeps a small, conservative
set of LLM models **warm** (resident, zero cold-start) but **yields** the
machine to the user's own work the moment they get busy — unloading warm
models when system load is high and restoring them when the host goes
idle again.

Two moving parts:

- A **system-load profiler** samples CPU utilization, available memory,
  and the load average every ~30 s, and learns a rolling **per-hour-of-
  day baseline** of "normal" load over days (persisted to
  `<cacheDir>/outpost/sysload.json`, so it survives restarts). It reports
  the host as **busy** when the current load is meaningfully above this
  hour's baseline **or** above absolute safety thresholds. Defaults:
  sustained CPU **>60%**, or available memory **<25%**. The verdict is
  **debounced** — a condition must hold ~2 min to enter busy, and the
  host must be quiet ~5 min to leave it — so a brief spike never yanks
  warm models.
- The **warm budget** is the conservative memory the host will dedicate
  to warm preload: `settings.budget_frac` × usable memory (default
  **0.33**, leaving ~2/3 for the OS and the user's apps — e.g. ~10 GB on a
  32 GB host). It drops to **0 whenever the host is busy**, so the host
  fully yields. A value outside `(0, 1]` is an activation **refusal**
  naming the setting, not a silent fallback. The fraction is applied to the
  running profiler, so changing it does not cycle the sampler and lose its
  learned baseline.

  The profiler itself is a **sensor, not a service**: cluster placement for
  virtual runtimes needs the same samples, so exactly one runs per daemon,
  started by whichever consumer asks first. Two would mean two writers of
  one state file.

The **desired warm set** (`warm_desired`) is the list of models cloudbox
last asked this host to keep warm. A supervisor loop unloads that set
while the host is busy and restores it (within the current budget) once
idle — so even mid-request the host protects the user's other work and
self-heals when quiet. `warm_desired` is persisted but managed by the
control endpoint, not edited directly.

Each LLM-pool registry push advertises the live signal to cloudbox:
`warm_budget_bytes` (0 when busy) and `busy`. These are advisory — the
control endpoint below re-checks the live budget before acting.

**Control endpoint — `POST /admin/warm`** (cloudbox → outpost through the
matrix tunnel; same tunnel-as-auth-boundary trust as `/admin/upgrade`, no
bearer at the HTTP layer, mounted only on paired hosts). Body:

```json
{ "model": "<name>", "mode": "load" | "shard" | "unload" }
```

- `load` — make the model resident with a persistent keep-alive
  (`keep_alive: -1`), pulling it first if missing. Idempotent.
- `shard` — ensure a shard is formed+serving the model (reuses the shard
  manager). Idempotent — a no-op if it's already the active shard model.
- `unload` — release the model (`keep_alive: 0`) and tear down the shard
  if it's the active one.

A `load`/`shard` that would exceed the warm budget (or arrives while the
host is busy) is skipped, not forced. Reply:

```json
{ "status": "...", "active_model": "...", "busy": false, "warm_budget_bytes": 0 }
```

where `status` is one of `loaded` / `already_resident` / `shard_started`
/ `already_active` / `unloaded` / `skipped_busy` / `over_budget`.

The route is always mounted and resolves the executor **per request**, so
enabling or disabling the warm unit takes effect without a restart. A
request that arrives while the unit is not active gets `503` with the
reason; it used to get `404`, indistinguishable from an outpost too old to
warm anything.

### Container sandbox provider

The `outpost.sandbox` unit exposes a **filtered** container endpoint at
`/app/sandbox/`, distinct from the raw `/app/podman/` passthrough. It
shares the same podman socket `DetectPodman()` finds, but every
`containers/create` and exec-create request is vetted: privileged
containers, host network / PID / IPC / UTS / user / cgroup namespaces,
host bind mounts (outside `settings.scratch_dir`), added capabilities,
device passthrough, and confinement-disabling `security-opt` /
`selinux_opt` are all rejected with a `403 {"message":"sandbox: …"}`.
This is the mount a thin client or an untrusted tenant talks to;
`/app/podman/` stays admin-only for trusted self-use.

The optional resource policy (all default 0 = "no explicit limit", the
filter then leaves the caller's value untouched):

| Setting | Declaration key | Meaning |
|---|---|---|
| Sandbox memory cap (MiB) | `settings.max_memory_mb` | per-container memory ceiling; clamps a larger request down |
| Sandbox CPU cap (cores) | `settings.cpus` | per-container CPU cap (docker NanoCpus) |
| Sandbox PIDs cap | `settings.pids_limit` | per-container process cap (fork-bomb defense) |
| Sandbox max containers | `settings.max_containers` | advertised concurrency ceiling (capacity report) |
| Sandbox image allowlist | `settings.allowed_images` | exact refs or `repo/*` wildcards; empty = any image |
| Sandbox scratch dir | `settings.scratch_dir` | sole host path prefix under which bind mounts are allowed; empty = forbid host binds (named volumes/tmpfs always ok) |
| Sandbox prewarm images | `settings.prewarm_images` | images the prewarmer keeps pulled so a remote create+start skips the pull cost; empty falls back to the concrete (non-wildcard) `settings.allowed_images` entries |

```bash
outpost builtins set --service sandbox=on \
  --service-set sandbox.settings.max_memory_mb=2048 \
  --service-set sandbox.settings.allowed_images=alpine:3,ghcr.io/acme/*
```

The **escape knobs are not declarable at all**: no setting re-enables
privileged mode, host namespaces, host binds outside the scratch prefix,
added capabilities or device passthrough. The mount always strips them, so
an operator cannot widen the sandbox by editing a declaration.

A policy change applies **live** — the filter reads it per request, so the
next `containers/create` sees the new cap without a restart. Cloudbox
discovers sandbox-bearing hosts via the `/apps` capability advertisement
(`{type:"sandbox"}`) and can probe `/app/sandbox/_pool/capacity` for
load-aware routing.

### File Browser

The `outpost.files` unit embeds a File Browser SPA in-process — the GUI
sibling of `/shell` and `/ssh` for browsing and downloading files —
registered as the `files` app so it rides the same per-app gate
(`require_login` + cloudbox elevation). It is **read-only + download-only
by default**: `settings.allow_write` flips every write op
(upload/edit/rename/delete) together. The embed is **single-user and
stateless** — no database. Scope and write mode come from the declaration;
every write to the in-process user no-ops, so a cloud-vouched user can
never turn a read-only browser into a writable one (write-enable is a
host-plane decision, not an in-app one). `settings.scope` confines the
browser to a directory (empty = the OS user's home). Per-user UI
preferences (view mode, hide-dotfiles, language, …) are kept **in the
browser's localStorage**, so they are per-device and never shared between
users of a shared instance. `files_signing_key` is the only File Browser
state still in `agent.json` (see the daemon-internal secrets table): it is
outpost's own secret, persisted so sessions survive a restart, and a
unit's `secrets` are vault *references* that cannot hold it.

`update_mode: "auto"` permits unattended fleet upgrades. With any other
value (including an omitted setting), a strictly newer verified release creates
one `upgrade` incident in the heal ledger and waits for operator approval.
Use `outpost apps heals` to list incidents and `outpost upgrade --repair <id>`
to approve the recorded HTTPS URL and SHA256 through the normal swap path.
Rollback retention and the auto-rollback watchdog remain enabled. Legacy
`auto_upgrade` and `auto_rollback_enabled` keys remain ignored.

A target becomes `stuck` after three declined/failed attempts, or after six
hours since its first failure. Records include running and target versions,
resolved artifact, checksum and failure reason. Automatic applies close their
informational record after the swap; queue acceptance alone is not success.
An unpaired host checks the newest verifiable release directly. Failed
managed-bashy reconciliation also produces an upgrade incident. Approval retries checksum resolution when the failed reconcile could not
reach the release service; no swap occurs without a resolved checksum.

`outpost peers upgrade <host>` resolves a target for an owned peer's platform.
Add `--approve` to invoke that peer's own `upgrade --from <url> --sha256 <hex>`
through peer exec and recheck the running daemon version. Shared or non-owned
peers are refused. Peer exec requires a configured SSH target bound directly
to the owned peer and an existing elevation session (`outpost connect`).
The initiating host records the repair in its local ledger.

Unpaired hosts still ignore pushes — the `/admin/upgrade` route only
mounts once cloudbox has issued an `access_token`.

#### Cloudbox-pushed upgrade flow

Cloudbox POSTs to `<this-host>/admin/upgrade` through the matrix
tunnel. No `Authorization` header — the route trusts
the tunnel as the auth boundary, the same model `/apps` and `/healthz`
already use. The daemon's main HTTP server binds 127.0.0.1 only, so
cloudbox-via-tunnel is the only party that can reach the route.
Defense-in-depth lives at the worker layer: the sha256 +
envelope.commit integrity checks, the Probe step (`<candidate> version
--json` must self-report envelope.commit), the dirty-build and
package-manager guards, and the quarantine of auto-reverted releases.
The envelope is shaped like:

```json
{
  "release_id": "v0.42.1-abc1234",
  "url": "https://releases.ai.dhnt.io/outpost/<sha>/outpost-darwin-arm64",
  "sha256": "<hex>",
  "commit": "abc1234",
  "min_from": "0f572aa"
}
```

The daemon downloads the binary (HTTPS, sha256-verified), execs the
candidate with `version --json` to confirm its self-reported commit
matches the envelope, hardlinks the live binary to
`<binary>.previous` (one-generation rollback retention), atomically
renames the candidate over the live path, and triggers a self-restart.
Each phase emits one JSONL entry to `<cacheDir>/outpost/upgrade.log`,
viewable via `outpost upgrade history` or the `outpost://upgrade-history`
MCP resource. Failed phases abort the swap without touching the live
binary.

Rollback: `outpost rollback` swaps `<binary>.previous` back over the
live binary and restarts. After rollback the previous file is gone —
re-upgrade if you want to climb forward again.

Auto-rollback watchdog (always on, no flag or config key): after
a self-upgrade swap — whether pushed from cloudbox or driven by
`outpost upgrade` — the daemon leaves a confirmation marker
(`upgrade-pending-confirm.json`). The new binary "confirms healthy" by
simply **staying up** for a dwell period — a purely local signal that
needs no cloudbox round-trip, so a good binary that boots during a WAN
outage still self-confirms and is never falsely reverted. If instead the
new binary crash-loops (never stays up long enough), the supervisor —
the always-up parent that survives a crash-loop — reverts
`<binary>.previous` on the next respawn and **quarantines** the bad
`release_id` so the pull-trigger doesn't re-apply it (clear with `outpost
upgrade unquarantine`). A revert is
refused (binary left in place) if `<binary>.previous` itself fails to
probe, so a double-brick never makes things worse. Ledger steps:
`confirm_ok`, `auto_rollback`, `auto_rollback_failed`.

Status codes the daemon returns to cloudbox:

| HTTP | Status | Meaning |
|---|---|---|
| 202 | accepted | upgrade staged + worker goroutine running |
| 200 | replay | same `release_id` already applied (idempotent; remembered across the post-swap restart via the upgrade ledger) |
| 409 | in_flight | another upgrade is currently running |
| 304 | same_commit | daemon is already at this commit |
| 403 | disabled | dirty local build, or binary owned by a package manager (brew/scoop/apt) — upgrade via that installer instead |
| 412 | min_from | daemon's current commit is older than `min_from` requires |
| 409 | quarantined | this `release_id` was auto-reverted on this host; refused until cleared or superseded |
| 400 | (invalid envelope) | required field missing or `url` is not https |

### Apps (live)

`apps[]` is a slice of `AppConfig`. Each entry:

| Field | File key | CLI flag on `apps add` | UI input |
|---|---|---|---|
| Name | `name` | (positional arg) | Name |
| Icon URL | `icon` | `--icon` | Icon URL |
| Scheme | `scheme` | `--scheme` | Protocol dropdown |
| Host | `host` | `--host` | Host |
| Port | `port` | `--port` | Port |
| Socket | `socket` | `--socket` | (unix/npipe only) |
| URL (single-string alt.) | (parsed into the above) | `--url` | (n/a) |
| Enabled | `enabled` | `--disabled` inverts; flip later with `apps stop` / `apps start` | Toggle |
| Require login | `require_login` | `--require-login` | Checkbox |
| LAN-only paths | `lan_only_paths` | `--lan-only-path /p` (repeatable) | Textarea |
| Index path | `index_path` | `--index-path` | Index path |
| Trust cloud identity | `trust_cloud_identity` | `--trust-cloud-identity` | Checkbox |
| Provisioning token | `provisioning_token` | auto-generated; rotate with `apps rotate-token` | Reveal / Copy / Rotate |

MCP equivalents: `outpost_upsert_app`, `outpost_delete_app`,
`outpost_set_app_enabled`, `outpost_rotate_app_token`,
`outpost_suggest_apps`.

App add / update is **live** — the running `AppRegistry` is mutated
under a mutex, no restart needed. App removal is also live.
`apps stop` / `apps start` (and `outpost_set_app_enabled`) flip
only the proxy gate — the upstream container/process is untouched.

### Outbound mounts (live)

`outbound[]` is a slice of `OutboundConfig`. Each entry:

| Field | File key | CLI flag on `outbound add` | UI input |
|---|---|---|---|
| Local path / identifier | `path` | `--path` | Path |
| Remote app name | `name` | `--name` | (auto from dropdown) |
| Remote host | `host` | `--host` | (auto from dropdown) |
| Remote OS user | `user` | `--user` | (auto from dropdown) |
| Scheme | `scheme` | `--scheme` (`http`, `tcp`, `ssh`) | Scheme |
| Local port | `local_port` | `--local-port` | Port (tcp/ssh only) |
| TTL override | `ttl_seconds` | `--ttl` | TTL selector |

MCP equivalents: `outpost_upsert_outbound`, `outpost_delete_outbound`,
`outpost_connect_outbound`, `outpost_disconnect_outbound`,
`outpost_suggest_outbound`.

Add / remove / connect / disconnect are all **live**. `connect`
requires the user's OS password on the remote host (human-in-the-loop
for agent calls).

### Cluster join (k3s-agent default)

| Field | File key | CLI | UI | MCP |
|---|---|---|---|---|
| Joined | `cluster.enabled` | `builtins set --cluster` / `cluster clear` | Inbound > Cluster | `outpost_set_builtins` / `outpost_clear_kubeconfig` |
| Real agent node | `cluster.runtimes.agent` | `builtins set --cluster-agent on|off` | Inbound > Cluster | `cluster_agent` |
| Virtual nodes | `cluster.runtimes.virtual` | `builtins set --cluster-virtual vk-native,vk-podman` | Inbound > Cluster | `cluster_virtual` |
| Apiserver URL | `cluster.api_url` | (fetched from cloudbox at boot) | display | (auto-fetched) |
| Bearer token | `cluster.token` | (fetched from cloudbox at boot) | `has_token` flag only | (auto-fetched; never read back) |
| CA bundle | `cluster.ca` | (fetched from cloudbox at boot) | `has_ca` flag only | (auto-fetched; never read back) |
| Node name override | `cluster.node_name` | (set in cloudbox's host record) | display | (managed in cloudbox) |

Save = restart (the cluster runtimes are built once at boot). A host may
run one real k3s-agent Node and one Node for each selected virtual-kubelet
backend concurrently. Virtual node names are `<node>-vk-native`,
`<node>-vk-podman`, and `<node>-vk-ollama`.

**Re-pairing to a different server.** `register` / `recover` keep
`cluster.enabled`, the runtime selection and the node name, but the cached
join (`api_url` / `token` / `ca` and the rest of the server-issued
membership — the same fields `cluster clear` wipes) is dropped when the
pairing moves to a different server, and re-fetched from the new one on the
next boot. "Different" means the server's HTTP base changed: another host
always counts; the same host on another port or scheme counts only when
that changes the rendered base. A same-server re-pair (a replacement
instance at the same address) keeps the join; a host joined to a peer plane
or hosting its own control plane keeps its credentials regardless. One log
line reports the drop. Older releases keep the previous server's join —
there, run `cluster clear --yes` then `cluster join` after re-pairing.

### Control-plane placement

Whether this host **hosts** the apiserver rather than merely joining one.
The apiserver can live on cloudbox, on a rented always-on box, or on this
machine — workers dial a tunnel server the same way in every case, so
switching placement is a configuration change, not a migration.

| Field | File key | CLI | UI | MCP |
|---|---|---|---|---|
| Host the apiserver | `cluster.control_plane` | `cluster control-plane on\|off` | Inbound > Cluster | `outpost_set_control_plane` |
| Tunnel bind address | `cluster.tunnel_bind_addr` | `cluster control-plane --bind-addr` | Inbound > Cluster | `outpost_set_control_plane` |
| Tunnel bind port | `cluster.tunnel_bind_port` | `cluster control-plane --bind-port` | Inbound > Cluster | `outpost_set_control_plane` |
| Join token | `cluster.tunnel_token` | `cluster control-plane token` | `has_tunnel_token` flag only | `outpost_control_plane_token` |
| Rotate the join token | `cluster.tunnel_token` | `cluster control-plane token rotate --yes` | — | `outpost_rotate_control_plane_token` |
| k3s node token | (k3s state, not `agent.json`) | `cluster token` | — | `outpost_cluster_node_token` |
| vk credential bundle | (minted on the plane, not `agent.json`) | `cluster control-plane vk-credential [--namespace …]` | — | `outpost_control_plane_vk_credential` |
| Hosted-plane kubeconfig | `cluster.control_plane_kubeconfig` | (edit agent.json) | — | — |
| Hosted apiserver address | `cluster.control_plane_api_addr` | (edit agent.json) | — | — |

The last two rows have **no CLI/MCP/UI surface yet** — they are set by
editing `agent.json`. That is a known gap, called out here rather than left
for someone to discover.

`cluster token` is the odd one out: the k3s node token is not an outpost
setting at all. k3s mints it inside the control-plane container and writes it
to `/var/lib/rancher/k3s/server/node-token`, which lives in a container VOLUME
— on macOS and Windows, inside podman's VM, so there is no host path to read.
The command reads it through a container exec and prints it to **stdout only**,
never to the daemon log, so it pipes cleanly:

```bash
outpost cluster token | ssh worker outpost cluster join 192.0.2.5 --token-stdin
```

`cluster control-plane vk-credential` mints (idempotently) the
**least-privilege virtual-kubelet bundle** a worker passes as
`cluster join --vk-bundle` when it selects a virtual runtime: a
ServiceAccount (`outpost-vk` in `outpost-system`, bound to the
`outpost-vk-node` ClusterRole) bearer token scoped to exactly what a vk node
does, the plane's CA, and the fail-closed namespace allow-list — one opaque
`outpost-vk1.…` string. `--namespace` names and provisions the allowed
namespaces (default `default`). The k3s node token above cannot stand in for
it (a node-join credential is not an apiserver bearer token), and the admin
kubeconfig never leaves this machine.

`control_plane_kubeconfig` is what the cluster-wide reconcilers (node
addressing, runtime capability) act through. It must be an admin kubeconfig
for the plane THIS host hosts — k3s writes one at
`/etc/rancher/k3s/k3s.yaml`. Empty means those reconcilers stay off, which is
the honest default: without credentials for the hosted plane there is nothing
they can legitimately act on. The visible symptom of leaving it unset on a
peer-hosted plane is `kubectl logs`/`exec` failing with a 502 while scheduling
and pod execution work fine.


Save = restart (the tunnel server is built once at boot, like every other
listener outpost owns).

Three behaviours worth knowing before you use this:

- **Enabling mints the join token** if the host does not have one, so you
  never end up with a control plane that is on but unjoinable. **Disabling
  preserves it** — deleting it would invalidate every worker as a side
  effect of an off/on toggle, and it is inert while nothing is listening.
- **The bind defaults to `127.0.0.1`**, on the assumption that workers reach
  it over the mesh. `--bind-addr 0.0.0.0` accepts joins directly from the
  network; status output flags that case explicitly.
- **The token is a credential** — this cluster's equivalent of the k3s
  node-token. It is deliberately absent from `outpost status` and from
  `cluster control-plane` status output, and is returned only by the
  reveal/rotate verbs, so reading cluster state never puts it on screen.
  **Rotating invalidates every worker's configuration**; they fail on their
  next reconnect until reconfigured.

Platform support per mode:

| mode | linux | macOS | Windows |
|---|---|---|---|
| `agent` (k3s-agent in a container) | yes | yes (podman VM) | yes (WSL VM) |
| `vk-native` / `vk-ollama` (pods → host processes) | yes | yes | yes |
| `vk-podman` (pods → libpod containers) | yes | yes | yes |

On Linux, selecting `vk-podman` starts a per-user Podman API service when no
reachable socket is detected. Provision the managed binary first with
`bashy podman`; the daemon uses only the binmgr cache for this service, never
Podman from PATH. The socket is under the user cache at
`outpost/podman/api.sock`. The service uses the bundled helper paths through
`CONTAINERS_CONF_OVERRIDE` (an existing operator override is respected) and
stops with the daemon.

For a peer-plane join with `--cluster-agent=off`, the daemon runs the
authenticated STCP apiserver visitor on loopback at `cluster.k8s_api_port`
(default 6443). Virtual nodes use this visitor. With the agent runtime enabled,
the container continues to own the visitor and publishes its dedicated bridge.


Two things to know before choosing a mode on macOS or Windows:

- **Pods in containers there run inside podman's Linux VM**, so the host
  GPU is not visible to them (Apple Metal can't be passed through, and
  the GPU device plugin only counts `nvidia.com/gpu`). A workload that
  needs the host's accelerator wants `vk-native`, which realizes pods as
  native host processes; a virtual node declares its own capacity, so it
  can advertise Metal as schedulable.
- **On Windows, podman serves its API through `win-sshproxy.exe`**, which
  it locates via containers.conf's `helper_binaries_dir` or
  `$CONTAINERS_HELPER_BINARY_DIR`. With neither, `podman machine start`
  reports success but publishes no endpoint — no pipe, no api.sock — and
  every client sees that as "podman is not installed". `bashy podman`
  provisions the helper and exports the dir, which is why outpost prefers
  `bashy podman` over a PATH podman when it brings the runtime up on
  Windows. A bashy older than that fix leaves the machine unreachable;
  upgrade bashy on the host, or set `$CONTAINERS_HELPER_BINARY_DIR` to a
  directory containing `win-sshproxy.exe` yourself. Outposts only join their
owning cloudbox's cluster — the older paste-a-kubeconfig path
(`outpost_set_kubeconfig`) was removed; cloudbox provides the kubeconfig
automatically once `cluster.enabled` is set.

### Joining a peer-hosted control plane

The worker-side twin of control-plane placement. Empty means "join the
cloudbox-hosted plane", which is the default and the historical behaviour.

| Field | File key | CLI | UI | MCP |
|---|---|---|---|---|
| Peer's tunnel endpoint | `cluster.join_endpoint` | `cluster join <endpoint>` | Cluster > Join a peer's plane | `outpost_cluster_join_peer` |
| Peer's tunnel token | `cluster.join_token` | `cluster join --token` / `--token-stdin` / `$OUTPOST_CLUSTER_JOIN_TOKEN` | `has_join_token` flag only | `outpost_cluster_join_peer` |
| Peer's STCP secret | `cluster.stcp_secret` | `cluster join --stcp-secret` / `$OUTPOST_CLUSTER_STCP_SECRET` | `has_stcp_secret` flag only | `outpost_cluster_join_peer` |
| Peer's k3s node token | `cluster.node_token` | `cluster join --node-token` / `$OUTPOST_CLUSTER_NODE_TOKEN` | `has_node_token` flag only | `outpost_cluster_join_peer` |
| Peer's vk credential bundle | `cluster.ca` + `cluster.token` + `cluster.allowed_namespaces` | `cluster join --vk-bundle` / `$OUTPOST_CLUSTER_VK_BUNDLE` | `has_vk_credential` flag + namespace list | `outpost_cluster_join_peer` (`vk_bundle`) |
| Local apiserver port | `cluster.k8s_api_port` | `cluster join --api-port` | — | `outpost_cluster_join_peer` |
| Agent Node on the joined plane | `cluster.runtimes.agent` | `cluster join --cluster-agent=on/off` | Inbound > Cluster (same field) | `outpost_cluster_join_peer` (`cluster_agent`) |
| Virtual Nodes on the joined plane | `cluster.runtimes.virtual` | `cluster join --cluster-virtual vk-podman,vk-native` | Inbound > Cluster (same field) | `outpost_cluster_join_peer` (`cluster_virtual`) |
| Which plane this host joins | (read-only) | `cluster join --show` | Cluster > Join a peer's plane | `outpost_cluster_peer_plane` |
| Revert to the cloudbox plane | (clears the four above) | `cluster join --clear` | Cluster > Join a peer's plane | `outpost_cluster_leave_peer` |
| Cloudbox's STCP secret (overlay relay) | `cluster.cloud_stcp_secret` | (captured automatically) | `has_cloud_stcp_secret` flag only | — |

Save = restart (cluster runtime config is read once at boot).

Five behaviours worth knowing:

- **A peer join needs FOUR values, not one.** The endpoint plus three
  credentials, all printed by the hosting machine:

  ```bash
  # on the host running the plane
  outpost cluster control-plane token   # endpoint + join token + stcp secret
  outpost cluster token                 # k3s node token

  # on the worker
  outpost cluster join 192.0.2.5:7000 --token T --stcp-secret S --node-token K10…
  ```

  A worker given a subset authenticates and then fails to reach the apiserver
  — a failure that reads like a broken network rather than a missing
  credential, which is why `--show` reports all three presences and warns when
  any is absent.
- **Joining enables cluster mode**, selecting the `agent` runtime when no
  runtime is configured. A join that persisted an endpoint and left the host
  not joining anything would be a config editor wearing a verb's name. An
  existing runtime selection is never overwritten.
- **A peer join can select virtual-kubelet runtimes.** `--cluster-agent` /
  `--cluster-virtual` write the same `cluster.runtimes.agent` and
  `cluster.runtimes.virtual` fields `builtins set` writes, with the same
  partial-update rules: an omitted flag leaves the persisted value alone, and
  `--cluster-virtual` replaces the complete set. Selecting a virtual runtime
  requires the vk bundle from the hosting machine — none of the other three
  join values is an apiserver bearer credential (the k3s node token in
  particular is not one), so the join is refused fail-closed unless the
  resulting config holds a vk credential, the peer CA, and a non-empty
  namespace allow-list, all of which the bundle carries.

  ```bash
  # on the host running the plane
  outpost cluster control-plane vk-credential --namespace workloads

  # agent + a vk-podman node on the joined plane
  outpost cluster join 192.0.2.5:7000 --token T --stcp-secret S --node-token K10… \
      --vk-bundle outpost-vk1.… --cluster-virtual vk-podman

  # vk only, no k3s agent
  outpost cluster join --cluster-agent=off --cluster-virtual vk-podman,vk-native \
      --vk-bundle outpost-vk1.…
  ```

  Applying a bundle persists `cluster.ca` + `cluster.token` +
  `cluster.allowed_namespaces` and clears a stale `client_cert`/`client_key`
  pair; a hand-provisioned k3s client-certificate pair satisfies the same gate.
  Naming NEITHER runtime flag is the default and is unchanged: the `agent`
  runtime, and only when nothing is selected yet. Naming either one is an
  explicit choice, so it does change an existing selection — that is the only
  way a join ever rewrites one. Deselecting everything at once is refused
  rather than silently reinstating the agent runtime.
- **This is independent of cloudbox pairing.** The host stays paired for apps,
  shell, the LLM pool and the fleet registry; only cluster membership moves.
  While a peer endpoint is set, the boot reattach deliberately leaves cluster
  credentials alone — cloudbox's node token describes a different cluster.
  The one exception is `cluster.cloud_stcp_secret`: cloudbox's own STCP
  secret, captured automatically (at pairing, boot reattach, and at the join
  itself before the peer's secret overwrites `stcp_secret`) and never typed by
  an operator. The peer-flannel worker's runtime container uses it to open a
  second frpc session directly to cloudbox carrying the `overlay-control`
  visitor — the only path a Tailscale (ts2021) registration can take to
  cloudbox's Headscale, since the public HTTPS URL cannot carry it. Without
  it the agent runtime refuses to start (a node whose flannel is pinned to an
  addressless `tailscale0` would join Ready and silently drop every pod
  packet); `has_cloud_stcp_secret` in the cluster status is the flag to check
  when that refusal appears in the logs.
- **The credentials are write-only.** `cluster.join_token`, `stcp_secret` and
  `node_token` are reported as `has_*` presence flags in `GET /api/config`,
  `outpost status` and every MCP status read, and there is no reveal verb on
  this side: the machine that minted them is the place to read them.
- **`--clear` reverts to the cloudbox-hosted plane** and clears all four
  fields — including the peer-issued node token and STCP secret, which
  describe the peer's cluster. It leaves cluster mode ON; use
  `outpost cluster leave` to stop being a node at all.

`outpost cluster build-runtime` resolves the signed DKS releases through yoke
`binmgr.EnsureFor` for the image's Linux architecture, with isolated foreign
caches. It checks ELF architecture and static linkage without executing target
binaries on the host. Outpost and its CNI plugin are cross-built from the
selected source checkout with cached dependencies.

Runtime bashy is built from its own pinned module at `c9c65d571ffb`
(`v1.0.0-rc.5-dev.0.20261016225530-c9c65d571ffb`), which pins yoke
`61be2116b8d9`. The build uses `GOWORK=off`, `CGO_ENABLED=0` and
`-tags=bashy_scratch,bashy_dks_runtime`: scratch removes the dynamic loader,
and the runtime tag includes the nft/mount/umount applets. Source and dependency
modules must already be in the Go cache; runtime cross-builds disable module
network access. Prewarm with `go mod download` in that bashy module as well as
in the selected outpost checkout. Both Linux architectures must pass the ELF
architecture and no-interpreter checks.

The scratch runtime image uses nftables and has no iptables or modprobe.
`hostPort` pods are unsupported: CNI portmap v1.5.1 requires iptables and is
omitted. Its bashy binary must be built with `-tags=bashy_scratch,bashy_dks_runtime`, providing
`/usr/sbin/nft`, `/bin/mount` and `/bin/umount` applets. Before starting the
runtime, the Linux host (or container VM) must have `br_netfilter`, `overlay`,
`nf_tables` and `vxlan` available. Preload these on the host; the entrypoint
warns with the names absent from `/sys/module`, and k3s only warns rather than
loading them successfully in this image.

To keep secrets out of argv and shell history, every credential has an
environment fallback and the join token can be read from stdin:

```bash
outpost cluster token | ssh worker outpost cluster join 192.0.2.5 --token-stdin
```

`--offline` writes `agent.json` directly for installer scripts that provision
a host before the daemon first starts.

### Applying bundles to a peer-hosted plane (live)

Install an app/bundle manifest set against a **peer-hosted** control plane,
addressed purely by a kubeconfig path — **no cloudbox anywhere on the apply
path** (no `access_token`, no `/api/v1`, no overlay credential fetch). All
surfaces converge on `admincore.BundleApply`; the standalone
`script/dks-peer-bundle-apply.sh` remains the shell-only twin. See
`docs/peer-dks-bundle-apply.md` for the full semantics.

| Field | File key | CLI | UI | MCP |
|---|---|---|---|---|
| Default kubeconfig venue | `cluster.bundle_kubeconfig` | `bundle apply --kubeconfig … --save-kubeconfig` | — | `outpost_apply_bundle` (`kubeconfig` + `save_kubeconfig`) |
| Show the persisted venue | (read-only) | `bundle kubeconfig` | — | `outpost_bundle_kubeconfig` |
| Apply a bundle | (operation, not persisted) | `bundle apply <file-or-dir>` | — | `outpost_apply_bundle` |
| Default OSS appstore catalog | `cluster.bundle_catalog` | `bundle install <name> --catalog … --save-catalog` | — | `outpost_install_builtin` (`catalog` + `save_catalog`) |
| Install an OSS built-in | (operation, not persisted) | `bundle install <name>` | — | `outpost_install_builtin` |
| Check an OSS built-in's live state | (read-only) | `bundle status <name>` | — | `outpost_builtin_status` |
| Remove an OSS built-in | (operation, not persisted) | `bundle uninstall <name>` | — | `outpost_uninstall_builtin` |
| List the effective catalog | (read-only) | `bundle catalog` | — | `outpost_bundle_catalog` |

Save = **live**. `cluster.bundle_kubeconfig` is read on each apply; changing
it never restarts the daemon (the operation touches the peer cluster, not
this daemon's own wiring).

Behaviours worth knowing:

- **Venue resolution order:** explicit `--kubeconfig` / `kubeconfig` arg →
  persisted `cluster.bundle_kubeconfig` → the conventional peer path
  `~/.kube/outpost-control-plane/k3s.yaml`. Whatever the source, the path is
  canonicalized (tilde, relative, `..`, symlinks all resolved) and the
  **cloudbox kubeconfig (`~/.kube/outpost.yaml`) is refused** — a symlinked
  or relative spelling of it included. A path that cannot be canonicalized
  fails; it is never "probably fine".
- **Readiness means rolled out.** The bounded wait (`--timeout`, default
  300 s) requires updated replicas — not merely ready ones — StatefulSet
  `currentRevision == updateRevision`, and `observedGeneration` caught up. A
  workload with `spec.replicas: 0` is a hard failure without the explicit
  `--allow-scale-to-zero` opt-in.
- **Custom resources wait for their CRD.** A CR whose CRD ships in the same
  bundle applies only after the CRD reports `Established` AND the type
  appears in discovery, bounded by `--crd-timeout` (default 60 s); timing
  out is a hard failure.
- **Failures roll back what the run created** — reverse order, bounded,
  best-effort — and report precisely what was and was not cleaned.
  Pre-existing objects are never deleted. `--no-rollback` opts out (still
  reported).
- **`--save-kubeconfig` persists only after a successful apply**, so a saved
  default that never worked can't become a trap for the next run.
- **Built-in names resolve only through the OSS appstore.** `bundle install
  headlamp` resolves exactly `builtin/headlamp/install.yaml` beneath an explicit
  `--catalog`, persisted `cluster.bundle_catalog`, or a sibling `appstore`
  checkout in the umbrella. Canonical-path containment rejects traversal and
  escaping symlinks. Unknown or unavailable assets fail closed; there is no
  cloudbox/private-manifest or network fallback. A catalog can also be a
  fetched, versioned appstore tree. Current compatible names are shown by
  `bundle catalog`; the OSS tree includes `core-storage`, `coredns`, `headlamp`,
  `gpu-device-plugin`, and other appstore built-ins.
- **`--save-catalog` persists only after a successful install** and requires an
  explicit `--catalog`.
- **`bundle status <name>` is read-only** — it applies nothing. It resolves
  the same `builtin/<name>/install.yaml` `bundle install` would apply and
  reports each object's live state (`exists`, `ready`, a short reason) using
  the identical readiness evidence the apply's rolled-out wait uses, so
  `installed`/`all_ready` mean exactly what a successful install would have
  confirmed. `--allow-scale-to-zero` mirrors the apply flag.
- **`bundle uninstall <name>` resolves the same manifest `bundle install`
  applies** and removes every object in reverse apply order — one delete
  failure does not stop the rest, and is reported precisely as an object the
  operator must remove by hand. It reuses the identical deletion mechanics an
  apply failure's own rollback uses, and the same cloudbox-kubeconfig venue
  guard. `--timeout` optionally bounds a wait for the deleted objects to
  actually vanish (finalizers, garbage collection); 0 (default) skips the
  wait.
- `--offline` runs the apply/status/uninstall in the CLI process against the
  on-disk `agent.json` — no running daemon required.

### Installing OSS appstore apps — Helm charts (live)

The **apps** half of the peer-DKS appstore parity surface — bundles/builtins
above are raw manifests; an appstore **app** names a Helm chart via
`apps/<id>/app.yaml` (+ optional `apps/<id>/values.yaml`) and is rendered
into one k3s `helm.cattle.io/v1` `HelmChart` custom resource, applied through
the identical `ApplyBundle`/`StatusBundle`/`DeleteBundle` engine the bundles
above use — no Helm CLI, no manifest templating, no shell interpolation of
any manifest/values field. See `docs/peer-dks-appstore-apps.md` for the full
semantics.

| Field | File key | CLI | UI | MCP |
|---|---|---|---|---|
| Default OSS appstore catalog | `cluster.bundle_catalog` (shared with builtins) | `appstore install <id> --catalog … --save-catalog` | — | `outpost_install_appstore_app` (`catalog` + `save_catalog`) |
| Default kubeconfig venue | `cluster.bundle_kubeconfig` (shared with builtins) | `appstore install <id> --kubeconfig … --save-kubeconfig` | — | `outpost_install_appstore_app` (`kubeconfig` + `save_kubeconfig`) |
| List installable app ids | (read-only) | `appstore list` | — | `outpost_appstore_apps` |
| Preview a validated app manifest | (read-only, no cluster) | `appstore show <id>` | — | `outpost_appstore_app` |
| Install an app into a namespace/release | (operation, not persisted) | `appstore install <id> --namespace … [--release …]` | — | `outpost_install_appstore_app` |
| Check an app's live state | (read-only) | `appstore status <id> --namespace …` | — | `outpost_appstore_app_status` |
| Remove an app's release | (operation, not persisted) | `appstore uninstall <id> --namespace …` | — | `outpost_uninstall_appstore_app` |

Behaviours worth knowing:

- **Namespace is required, always.** `--namespace` names the per-user/tenant
  namespace the chart installs into; there is no default — a caller cannot
  silently land in a shared namespace. `--release` (default: the app id)
  distinguishes multiple instances of one app within one namespace.
  `<namespace>-<release>` is the deterministic HelmChart object name (and
  therefore the Helm release name) install/status/uninstall all recompute
  identically, so the three operations can never target different objects.
- **Fails closed on an unsupported AppEntry envelope, id, or chart.**
  `apps/<id>/app.yaml` is the real `appstore.dhnt.io/v1` `AppEntry` shape: it
  must declare `apiVersion: appstore.dhnt.io/v1`, `kind: AppEntry`, a
  `metadata.id` matching the catalog directory, and a `spec.chart` with an
  `https://`/`oci://` `repo`, a `name`, and a safe pinned `version` (never a
  floating `latest`) — any other value is refused, never a best-effort
  partial install. There is no runtime license/platform field: license
  compatibility is enforced by dhnt/appstore curation (an OSS-only, reviewed
  catalog), not by a field the genuine entries do not carry. `appstore show`
  runs the identical validation read-only, so an operator can see why an app
  is unsupported before naming a kubeconfig.
- **No Helm CLI, no template execution in this process.** `values.yaml` is
  embedded byte-for-byte as the HelmChart CR's `spec.valuesContent`; the
  k3s helm-controller already built into every peer-hosted DKS control plane
  performs the actual `helm upgrade --install`, in-cluster, from the
  object's structured spec fields.
- **Uninstall never deletes the target namespace** — it may host other apps
  for the same user; only the HelmChart CR is removed.
- Reuses the identical catalog confinement (traversal/symlink-escape
  refused) and cloudbox-kubeconfig venue guard the builtins path uses.
- `--offline` runs install/status/uninstall/show/list in the CLI process
  against the on-disk `agent.json` — no running daemon required.

### Networking (boot-time-bound)

| Field | File key | CLI | UI | MCP |
|---|---|---|---|---|
| Matrix-tunnel ingress bind | `local_addr` | `start --addr`, `config set --local-addr`, `$AGENT_ADDR` | Pair tab > Advanced | `outpost_set_networking` |
| VNC upstream for /desktop | `vnc_addr` | `start --vnc-addr`, `config set --vnc-addr`, `$AGENT_VNC_ADDR` | Pair tab > Advanced | `outpost_set_networking` |
| Admin UI + MCP bind | `admin_addr` | `start --admin-addr`, `config set --admin-addr`, `$OUTPOST_ADMIN_ADDR` | Pair tab > Advanced | `outpost_set_networking` |

Defaults:

- `local_addr` → `127.0.0.1:0` (random port)
- `vnc_addr`   → `127.0.0.1:5900`
- `admin_addr` → `127.0.0.1:17777`

`/desktop` speaks to whatever VNC server answers at `vnc_addr`: macOS Screen
Sharing (Apple ARD — the browser sends the OS user + password), or any server
offering VNC Authentication or None (TightVNC/UltraVNC on Windows, x11vnc/
TigerVNC on Linux — the browser sends an empty user + the VNC password). When
Desktop is on and the mesh is up, the relay is also published to authenticated
mesh peers as mesh service `desktop` (a loopback listener serving `/desktop`
alone), so a peer's bashy app can open this screen over the direct link with
`outpost mesh listen <peer-id> desktop` — no cloudbox on that path.

Binding `admin_addr` to `0.0.0.0:17777` makes the admin UI / MCP
reachable from the LAN; outpost logs a warning at startup and the
session-cookie gate is enforced on every `/api/*` call (no first-run
bypass).

Use `--admin-addr '<clear>'` (or empty string in the SPA) to revert
a field to its default.

### Mesh direct messages (restart required)

On a paired host with the mesh enabled, `outpost chat send CONTACT TEXT`
queues a message, `outpost chat read CONTACT` reads the local offline cache,
and `outpost chat list` lists cached contacts. The peer must be reachable
for delivery. Messages default to `steward`. Use `--to owner` to address the owner.

| Setting in `agent.json` | Default | Effect |
|---|---|---|
| `chat_messages_per_hour` | 30 | Maximum new inbound messages from each contact within a rolling hour |
| `mesh_public_relays` | Empty | Additional circuit-relay v2 multiaddrs, each ending in `/p2p/<relay-id>`, for AutoRelay and hole punching |

### Intra-home distributed-inference backend (cluster LLM)

| Field | File key | CLI | UI | MCP |
|---|---|---|---|---|
| Cluster backend endpoint | `cluster_llm_endpoint` | `config set --cluster-llm-endpoint URL` | Pair tab > Advanced | `outpost_set_networking` |
| Cluster backend API key | `cluster_llm_api_key` | `config set --cluster-llm-api-key KEY` | Pair tab > Advanced | `outpost_set_networking` |

When this home runs a distributed-inference backend (GPUStack first;
any runtime that publishes the same OpenAI `/v1-openai` surface later)
that tensor/pipeline-splits a single model across several machines, set
`cluster_llm_endpoint` to its base URL (e.g. `http://127.0.0.1:18080`).
The Ollama pool watcher then attaches a cluster descriptor to its
registry push so cloudbox's router can send a model too large for any
one machine to this home. Detection is HTTP-probe only — outpost never
launches the backend (the operator runs it as a container against the
ycode-published podman socket).

`cluster_llm_api_key` is optional: without it the backend is still
detected as running (the admin UI shows it), but the worker/VRAM
aggregation that tells cloudbox "this cluster can hold an N-byte model"
needs the key — GPUStack's management API is Bearer-gated — so the
cloudbox size filter stays inert until a key is supplied. Empty
`cluster_llm_endpoint` (the default) disables detection entirely: the
outpost stays an ordinary single-machine pool member. Both are
boot-time-bound (a change restarts the daemon). The key is redacted
from `SafeView` like other secrets.

### Provisioned cloud GPU worker (bootstrap env)

| Field | Env | CLI | UI | MCP | Effect |
|---|---|---|---|---|---|
| Provision request id | `$OUTPOST_GPU_WORKER_REQUEST_ID` | — (set by the worker bootstrapper) | — | — | Boot-only |
| Idle stop | `$OUTPOST_GPU_WORKER_IDLE` (default `20m`) | — | — | — | Boot-only |
| Session cap | `$OUTPOST_GPU_WORKER_MAX_SESSION` (default `4h`) | — | — | — | Boot-only |

A host created by a cloud GPU provision request runs with
`OUTPOST_GPU_WORKER_REQUEST_ID` set, in the daemon's service environment, to
the id of that request (1-64 chars). It is the only knob: no `agent.json` key,
because nothing but the bootstrapper should ever set it. On every other host
it is unset and nothing changes.

When it is set, the `outpost.ollama-pool` registry push
(`POST /api/v1/llm/registry`) carries an optional top-level `worker` object
next to the usual model list:

```json
"worker": {"request_id": "<provision request id>", "vram_bytes": 85899345920, "gpu_model": "<device name>"}
```

`vram_bytes` (total across the host's NVIDIA GPUs) and `gpu_model` (first
device, clamped to 64 chars) are measured on the host: `/proc/driver/nvidia`
must exist, and the numbers come from the driver's own `nvidia-smi` — no
distro package. Fail soft: when the GPU cannot be measured, or the request id
is outside 1-64 chars, the block is omitted (logged once) and the push goes
out without it — an out-of-contract block would get the whole push rejected.
A failed measurement is retried on the next poll; a successful one is cached
and folded into the push content hash, so the master persists it.

**Guest stop watchdog.** A provisioned worker also stops itself, so a lost
control plane can never leave a GPU running. This is a second, independent
stop beside the master's keep-alive stop. It arms only when BOTH hold
(every other host is unchanged):

- `OUTPOST_GPU_WORKER_REQUEST_ID` is set, **and**
- an independent machine fact: the host is an EC2 instance per DMI —
  `/sys/class/dmi/id/sys_vendor` or `/sys/class/dmi/id/board_vendor` reads
  exactly `Amazon EC2`.

The second fact is defense in depth: one leaked env var on a Linux desktop
must never power it off. When the env var is set but the machine fact is
absent (no DMI, as on macOS/Windows/most containers, or another vendor), the
watchdog stays unarmed and logs the refusal reason once at boot. If the
first-boot bootstrap later writes a handoff marker, it becomes a further
required fact behind the same check (path + request id must match).

Once armed it fires on whichever comes first:

- **idle** — no model resident in Ollama's `/api/ps` and no inference in
  flight through `/app/ollama/*` for `OUTPOST_GPU_WORKER_IDLE` (default `20m`,
  deliberately longer than the master's warm window so the master's stop
  normally wins). A failed `/api/ps` probe counts as idle: a dead daemon does
  not keep the GPU up.
- **max_session** — host uptime past `OUTPOST_GPU_WORKER_MAX_SESSION`
  (default `4h`) regardless of load. Uptime is the host's (`/proc/uptime`),
  so a daemon restart does not reset the cap.

Both take Go durations (`45m`, `2h30m`); an unparseable or non-positive value
keeps the default and is logged — a typo never disables the stop. The probe
does not depend on the `outpost.ollama-pool` unit being enabled.

On trigger the daemon logs the reason, sends one final registry push (best
effort; skipped when the pool is off or the master is unreachable), then
powers the host off via the OS: `systemctl poweroff`, else `poweroff`, else
the `reboot(2)` power-off. The instance is launched with shutdown behavior =
stop, so power-off STOPS it — never terminates it. A refused power-off is
logged at error level and retried every 30 s, never swallowed.

### Peer image distribution (recipes, not blobs)

| Field | File key | CLI | UI | MCP | Effect |
|---|---|---|---|---|---|
| Peer image distribution opt-in | `peer_image.enabled` | `builtins set --peer-image` / `agent.json` | Inbound > Built-ins | `outpost_set_builtins` | Restart |
| Mesh service for recipe index | `peer_image.service` | `builtins set --peer-image-service` / `agent.json` | Inbound > Built-ins | `outpost_set_builtins` | Restart |

Peer image verbs:

| Verb | CLI | MCP Tool | Arg(s) | Side-effect class |
|---|---|---|---|---|
| Publish recipe | `outpost peer-image publish` | `outpost_publish_image_recipe` | `name`, `body` | Live |
| Resolve mesh peers | `outpost peer-image mesh-resolve` | `outpost_mesh_resolve_image_recipes` | `service`, `minimum` | Live |
| Ensure image resident | `outpost peer-image ensure` | `outpost_ensure_image` | `name` | Live |
| Challenge report | `outpost peer-image report` | `outpost_report_image` | `node`, `ref`, `recipe_digest`, `nonce` | Live |

### Admin allowlist

| Field | File key | CLI | UI | MCP |
|---|---|---|---|---|
| OS-auth admin emails | `admin_users` (`[]string`) | `config set --admin-users a@x,b@x` / `--clear-admin-users`, `$MATRIX_ADMIN_USERS` | Pair tab > Advanced | `outpost_set_networking` (with `set_admin_users=true`) |

Empty list = legacy behavior (anyone who can prove the OS password
is admin). Non-empty = strict allowlist; non-listed OS users get
`user` role. Ignored when `auth_url` is set (the external endpoint
owns role assignment then).

Normalization on save: trim, lowercase (emails are case-insensitive),
dedup.

### Credentials internal to outpost

These exist for the daemon's own auth surfaces. They are auto-managed
and never need operator input under normal use.

| Field | File key | Rotated via | Purpose |
|---|---|---|---|
| Admin UI session HMAC key | `admin_session_key` (`[]byte`) | (auto on first boot; persists across restarts) | Signs the SPA's session cookies |
| MCP bearer token | `mcp_bearer_token` (hex) | `mcp rotate-token` / `outpost_rotate_mcp_token` / SPA "Rotate" button | Auth for the MCP server at `/mcp/*` |
| File Browser signing key | `files_signing_key` (`[]byte`) | (auto on first use; persists across restarts) | Signs the stateless File Browser embed's session JWTs so sessions survive a daemon restart |

The MCP bearer is shown to the operator (it's what they paste into
`.mcp.json`). The admin-UI session key is never exposed — only the
SPA needs to know it exists.

## Inspecting current state

| Surface | Command |
|---|---|
| CLI table | `outpost status` (paired + builtins + apps + outbound) |
| CLI table | `outpost config show` (networking + admin users) |
| CLI table | `outpost builtins show` |
| CLI JSON | any of the above with `--json` |
| File raw | `cat ~/.config/matrix/agent.json` (mode 0600 — same OS user) |
| MCP resource | `outpost://status` (paired-or-not + agent name) |
| MCP resource | `outpost://config` (full redacted FileConfig) |
| MCP resource | `outpost://apps` |
| MCP resource | `outpost://outbound` |
| UI | the SPA at `http://127.0.0.1:17777` after pairing |

`outpost://config` is the canonical machine-readable snapshot —
identical shape to what the SPA's `/api/config` returns, with every
secret redacted (`token` → `has_token: true/false`, etc.).

## Consistency invariants

By design, all four surfaces converge on a single business-logic
layer (`internal/agent/admincore`). Concretely:

- The admin UI's `POST /api/<x>` and the MCP tool `outpost_<x>` and
  the CLI subcommand `outpost <x>` all call the same admincore method.
- Validation runs once. The CLI can't accept a config the UI would
  reject, and vice versa.
- A change made through one surface is visible on the other two
  immediately — they share the same in-memory `AppRegistry`,
  `OutboundManager`, and (after rotation) `MCPBearerToken`.
- The file is the source of truth; the in-memory mirrors are
  rehydrated from it on every operator-driven save.

If you find a setting where one of those invariants is broken, that
is a bug — file it.
