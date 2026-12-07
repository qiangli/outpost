# Unpaired peer discovery and direct chat

Sprint 809 story 8 calls for two agents on separate unpaired Outposts to
discover each other and exchange a message and reply, with one received record
per message and zero hosted-plane requests. The current daemon supports LAN
discovery while unpaired. Its direct chat requires pairing, including when
the eventual libp2p stream would stay on the LAN. The live two-host run is
pending.

## Discovery and identity

- **LAN inventory.** With `discovery_enabled` on and an SSH host key present,
  [the daemon](../cmd/outpost/discovery_wiring.go) browses DNS-SD
  `_outpost._tcp` on startup and every 30 seconds, ignores its own SSH key
  fingerprint, and merges sightings into an expiring cache. Discovery is off
  by default. The discovery worker advertises when an SSH WebSocket or HTTP
  discovery port is configured. The LAN SSH service can publish its own
  record independently. A bare mDNS record is unverified. HTTP discovery can
  verify a signed peer hello using the SSH public key. LAN gossip can merge
  observations into the same cache, and hosted NAT hints require a token and
  hosted endpoint.
- **Peer list.** `bashy peer peers list` forwards to
  [`outpost peers list`](../cmd/outpost/peers.go), which reads
  `outpost://peers` from the local daemon over MCP. The table shows Outpost
  agent name, assigned local name, abbreviated SSH-fingerprint peer ID,
  trust, advertised pairing state and endpoints. Use `--json` for full IDs
  and metadata. A row is a discovery observation, separate from a live mesh
  connection. `bashy peer status` maps to the account-scoped hosted
  `outpost peers status` and should be omitted from this check.
- **Mesh discovery.** [A libp2p host](../internal/agent/mesh/host.go) has its
  own key-derived peer ID. Its
  [mDNS service](../internal/agent/mesh/mdns.go) advertises and discovers
  on-link addresses under the `dhnt-outpost-mesh` tag and attempts direct
  dials. [Rendezvous](../internal/agent/mesh/rendezvous.go) uses authenticated
  hosted signaling to announce mesh identity and candidates
  (`/api/v1/peer/announce`), fetch the paired peer list (`/api/v1/peers`),
  and coordinate dials through `/api/v1/peer/connect` and
  `/api/v1/peer/inbox`. Configured or hosted relay addresses can provide a
  fallback path. The [daemon](../cmd/outpost/main.go) constructs the mesh only
  when mesh or sharding is enabled **and** the effective access token is
  present. An unpaired daemon therefore has neither mesh mDNS nor hosted
  rendezvous. The independent LAN inventory can still work.
- **Agent identity.** The LAN inventory identifies the Outpost host by its
  SSH key fingerprint and can carry its configured Outpost agent name. It
  does not enumerate Claude, Codex, Antigravity, Muse or OpenCode sessions.
  The daemon's chat sender identity is the paired owner contact. The
  receiver checks that identity against the ticket subject and membership
  and binds the ticket to the sender's libp2p peer ID. An unpaired session
  has no Outpost direct-chat contact, even if Bashy knows its local tool or
  agent name. The `steward` and `owner` options specify recipient roles.

## Direct messages and the test blocker

[`outpost chat`](../cmd/outpost/chat.go) maps send, read and list to
`mesh_send`, `mesh_read` and `mesh_list` on the daemon over MCP. Send
appends a queued event with a message ID and a per-contact sequence number.
`--request-id` lets the caller retry the same send with the same ID and
content. The worker drains the outbox on startup, on send and on rendezvous
activity. It requests a signed chat ticket and recipient peer ID and
addresses from `POST /api/v1/peer/chat-ticket` before sending message frames
over libp2p `/dhnt/chat/1`. This hosted request is required even with a
direct mesh link. Message text travels in the peer stream. A stream can
also use a relay.

The [receiver](../internal/agent/mesh/chat.go) validates the ticket and
membership, checks message fields and rate limits, and deduplicates by
contact and message ID. The [journal](../internal/agent/mesh/chat_store.go)
is an append-only JSONL file per owner/contact under `sphere/chat` in the
daemon config directory. The receiver appends a received record and, after
handling it, acknowledges the ID. The daemon sink invokes local
[`bashy steward inbound`](../cmd/outpost/chat_inbound.go). A handled retry
with the same message gets another acknowledgement without a second
received row. The sender records delivery on receipt of the acknowledgement.
Read returns local history, including outbound rows. Repeating a full read
shows the same rows again. `--since ID` returns rows after that cursor.
Exactly once here means one received row per sent ID, with no further rows
after the last observed ID in a quiet conversation.

The mesh and peer-plane fixtures can create multiple libp2p hosts in one
process with separate keys and use a loopback HTTP fixture. The mesh host
fixture disables multicast and uses ephemeral ports on wildcard listeners.
The constraint
is daemon wiring and authorization. `startMeshChat` requires a mesh host,
a rendezvous client, a paired owner, a valid ticket key and a grant source.
The [MCP server](../internal/agent/mcpapi/server.go) registers chat tools
only when that object exists. At the library level, `mesh.NewChat` also
requires a ticket key, membership callback and ticket provider.
`sendBatch` always calls the provider, and the receiver always verifies a
ticket. A locally signed ticket or fake signing server would supply the
pairing and membership machinery absent from the story, even if traffic
stayed on loopback. Separate daemon homes would still take the same startup
branches. There is no unpaired exchange test in this change.

## Existing test evidence

| Test | What it proves |
| --- | --- |
| `TestBuildTXTRecords`, `TestParseTXT` (discovery) | DNS-SD metadata encoding and parsing, including omitted empty fields and the parsing of advertised fields. |
| `TestCacheUpsertMerge` (discovery) | Observations for the same peer ID merge in the inventory cache. |
| `TestHTTPDiscoveryFullRoundtrip` (discovery) | The loopback HTTP fixture completes the challenge, signed hello, verification and peer query. |
| `TestHostsConnectDirect`, `TestStatusNamesAConnectedPeer` (mesh) | With explicit peer addresses, libp2p connects directly and its status can show the identified remote Outpost name. This checks mesh status rather than the LAN inventory resource. |
| `TestMDNSNotifeeSelfSkip`, `TestMDNSNotifeeAlreadyConnectedSkip` (mesh) | Injected mDNS callbacks leave self and existing connections alone. The hosts have real multicast disabled. |
| `TestDiscoverAndDialResolvesAlias` (mesh) | Rendezvous uses a fake hosted peer list to resolve a paired alias and dial the peer. |
| `TestChatTicketRequest` (peerplane) | A loopback HTTP endpoint checks the authenticated ticket request and returns ticket and peer metadata. |
| `TestChatMembershipStream` (mesh) | A ticketed stream rejects invalid credentials, replay, spoofing, oversized messages and revoked membership. Fresh-ticket retries of one handled message yield one cache row and one sink call, including across cache reload. It also checks rate limiting across reload. |
| `TestChatOfflineOutboxRecovery` (mesh) | A queued send survives restart and a partial journal tail, the same request ID is idempotent, and a rendezvous wake drains two messages in order using locally issued tickets. |
| `TestChatCmdCallsMeshTools` (CLI) | Send, read and list call their mesh tool names with the expected arguments through a stub runner. |

Together these tests leave real multicast discovery between two machines,
the Bashy-to-daemon discovery and chat workflow, an unpaired request and
reply, and zero hosted-plane traffic for a successful exchange unverified.

## Two-host procedure

Use dedicated Host A and Host B on the same multicast-capable LAN, with
client isolation off and the necessary LAN listeners reachable. Both
Outposts must already be running, with LAN discovery enabled and an
advertisable service on each. Confirm both have no pairing or active
attachment, no effective access token, and no hosted portal, signaling or
relay configured for the run. Use local MCP on each host, with its local
config and credential where needed. Clear remote target overrides for the
session. Keep LAN and loopback access during the run and block hosted egress
on the test hosts, with process-scoped network or firewall evidence for
attempted hosted requests as well as successful connections.

Run the shared command sequence from each supported tool's local terminal
or command executor. The optional connect commands are for tool setup with
the operator's consent. If the tool already runs local commands with Bashy
on its path, the sequence needs no additional agent MCP registration, inbox
hook, or hosted Bashy connector. It does need a Bashy build with the
`peer` command and a compatible Outpost binary on PATH or selected with
`OUTPOST_BIN`. Reopen the tool session as needed to pick up its wiring.
Connecting any tool leaves the Outpost chat pairing requirement in place.

| Tool | Optional Bashy connect command |
| --- | --- |
| Claude Code | `bashy install-agent claude --all` |
| Codex CLI | `bashy install-agent codex --all` |
| Antigravity | `bashy install-agent agy --all` |
| Muse | `bashy install-agent muse --all` |
| OpenCode | `bashy install-agent opencode --all` |

1. On each host, run `outpost status --local-presence` and
   `outpost status` to verify the local daemon is running and unpaired.
   Run `bashy peer peers list --json`. Allow a browse cycle if necessary.
   Verify the other role appears with `paired: false` and a LAN endpoint.
2. On Host A, try `bashy peer chat list --json` to check whether the chat
   tools are available. The current unpaired daemon cannot service this
   command because it has no `mesh_list` tool. Record the failure and
   leave the hosts unpaired. This is the stopping point on this revision.
3. When an unpaired chat implementation is available, use its supported
   contact identifiers for `CONTACT_A` and `CONTACT_B`. This revision
   has no way to derive a chat contact from an unpaired peer row. From
   Host A run `bashy peer chat send "$CONTACT_B" "proof A to B RUN_ID"`.
   From Host B run `bashy peer chat read "$CONTACT_A" --json` and
   check for exactly one `received` row with A's returned ID and text.
   Use a fresh run marker in place of `RUN_ID`. Repeat the read with
   `--since` and the received ID before replying, expecting an empty
   messages array in the quiet test conversation.
4. From Host B run `bashy peer chat send "$CONTACT_A" "proof B to A RUN_ID"`.
   From Host A run `bashy peer chat read "$CONTACT_B" --json`, checking
   for exactly one `received` row with B's returned ID and text. Repeat
   with `--since` and B's ID, expecting an empty messages array. Check
   both full histories again for duplicate received rows of either ID.

Record the tool and build versions per role, run time, sanitized local
presence and pairing state, reciprocal LAN sightings, command exit results,
and any availability failure. For a completed exchange, also record the
two message IDs, received row counts, cursor results, acknowledgements or
delivered statuses and the LAN-only transport evidence for the entire run.
Keep real hostnames, logins, network addresses and credentials out of the
public evidence. Refer to the machines by role.
