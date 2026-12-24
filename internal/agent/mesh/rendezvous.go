package mesh

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/peerstore"
	"github.com/libp2p/go-libp2p/p2p/net/swarm"
	ma "github.com/multiformats/go-multiaddr"

	"github.com/qiangli/outpost/internal/agent/peerplane"
	"github.com/qiangli/outpost/internal/agent/peerstatus"
	"github.com/qiangli/outpost/internal/agent/recovery"
)

// Rendezvous wires the mesh Host to cloudbox's peer-signal surface — the SOLE
// rendezvous for the fabric (no third-party discovery; every outpost already
// holds a tunnel to cloudbox). Each tick it announces this host's peer id +
// dialable multiaddrs, discovers the paired-host list, and dials each peer.
// libp2p upgrades the link to a direct hole-punched one (DCUtR) where possible;
// cloudbox only brokers the introduction — the bytes then go peer-to-peer.
// See docs/libp2p-mesh-transport.md.
type Rendezvous struct {
	host        *Host
	agentName   string
	cloudboxURL string
	accessToken string
	hc          *http.Client
	signal      *peerplane.Client
	log         *slog.Logger
	interval    time.Duration

	// hostPeers maps a paired host name → its libp2p peer id, learned each
	// tick from the connect/dial loop (the same cloudbox host↔peer-id
	// resolution shard discovery uses). It's the bridge that lets a
	// hostname-keyed caller (peer-status rows) ask the mesh — which knows
	// peers only by id — for the live link class to that host.
	mu        sync.Mutex
	hostPeers map[string]string
	// ownedHosts holds the host names last reported by peerstatus.Fetch with
	// Owned && !Shared; ownedPeerIDs maps those hosts' rendezvous-learned peer
	// IDs (never populated from drainInbox or mDNS).
	ownedHosts   map[string]bool
	ownedPeerIDs map[peer.ID]string // peer ID → owning host name

	// On-demand single-flight refresh for owned peers that dial us before the
	// first periodic tick or during the first minute after a restart.
	ownedRefreshMu     sync.Mutex
	ownedRefreshing    chan struct{}
	lastOwnedRefreshAt time.Time

	// aliases maps the lower-cased ALIAS cloudbox files a paired host under
	// to that host's REGISTERED name — the only key hostPeers is ever written
	// with (the connect/dial loop labels peers by p.Host). Learned from the
	// same /api/v1/peers fetch discoverAndDial already performs, so it costs
	// no extra round-trip. Without it a hostname-keyed caller that used the
	// alias (`outpost reach <alias>`) missed the lookup, the mesh rung
	// reported nothing, and the caller was silently downgraded to the
	// cloudbox relay while the registered spelling took the direct link.
	aliases map[string]string

	// dialState holds the per-peer reconnect-sweep backoff so a flapping or
	// unreachable peer isn't force-dialed every ~30s. A same-LAN peer that
	// reconnects and stays connected is skipped by peersToRedial (never re-dialed
	// by the sweep); a genuinely-remote peer that connects-via-relay then drops
	// gets its re-dial interval grown 30s→1m→2m→…→10m so the churn dies and the
	// mesh peer set stabilizes. Guarded by its own mutex, separate from mu.
	dialMu    sync.Mutex
	dialState map[peer.ID]*peerDial
	// observedLinks is owned by the reconnect sweep. Keep only known peers.
	observedLinks map[string]bool

	// extraCandidates, when set, supplies the peer-plane prober's "ip:port"
	// candidates so THIS announce carries them too. The mesh and the prober
	// share one cloudbox PeerNode row whose candidates column is overwritten
	// wholesale on every announce; publishing the union from both sides is what
	// keeps either announcer from wiping out the other's addresses. The peer id
	// side of the same collision is handled by peerplane.Service.SetIdentity.
	// Guarded by mu.
	extraCandidates func() []string
	chatWake        func() // installed before Run
}

// peerDial is the reconnect-sweep backoff record for one peer: how long the
// current backoff window is, when it was last dialed, and the earliest instant
// the sweep may dial it again.
type peerDial struct {
	backoff      time.Duration
	lastDialAt   time.Time
	nextEligible time.Time
}

// NewRendezvous builds the rendezvous client for a mesh host. cloudboxURL +
// accessToken are the paired outpost's existing cloudbox credentials (the same
// the peerplane + registry push use).
func NewRendezvous(host *Host, agentName, cloudboxURL, accessToken string, log *slog.Logger) *Rendezvous {
	if log == nil {
		log = slog.Default()
	}
	hc := &http.Client{Timeout: 15 * time.Second}
	return &Rendezvous{
		host:         host,
		agentName:    agentName,
		cloudboxURL:  cloudboxURL,
		accessToken:  accessToken,
		hc:           hc,
		signal:       &peerplane.Client{BaseURL: cloudboxURL, Token: accessToken, HC: hc},
		log:          log,
		interval:     60 * time.Second,
		hostPeers:    make(map[string]string),
		ownedHosts:   make(map[string]bool),
		ownedPeerIDs: make(map[peer.ID]string),
		aliases:      make(map[string]string),
		dialState:    make(map[peer.ID]*peerDial),
	}
}

// SetExtraCandidates installs a provider of additional candidates (the
// peer-plane prober's "ip:port" list) folded into every announce. nil clears.
func (r *Rendezvous) SetExtraCandidates(fn func() []string) {
	r.mu.Lock()
	r.extraCandidates = fn
	r.mu.Unlock()
}

// SetChatWake registers an outbox wakeup before the rendezvous starts.
func (r *Rendezvous) SetChatWake(wake func()) { r.chatWake = wake }

func (r *Rendezvous) wakeChatOutbox() {
	if r.chatWake != nil {
		r.chatWake()
	}
}

// announceCandidates is the candidate set one announce publishes: this host's
// dialable multiaddrs plus whatever extra provider is installed, de-duplicated.
func (r *Rendezvous) announceCandidates() []string {
	r.mu.Lock()
	fn := r.extraCandidates
	r.mu.Unlock()
	var extra []string
	if fn != nil {
		extra = fn()
	}
	return peerplane.MergeCandidates(r.host.dialableAddrs(), extra)
}

// LinkClassForHost returns the mesh link class ("tp"/"lan"/"wan"/"") of the
// DIRECT connection to the named paired host. Back-compat shim over
// LinkInfoForHost (which also carries the LAN label).
func (r *Rendezvous) LinkClassForHost(host string) string {
	return r.LinkInfoForHost(host).Class
}

// LinkInfoForHost returns the mesh link class AND the LAN label (which local
// LAN the direct link rides over) for the named paired host, or a zero
// LinkInfo when the host's peer id isn't known yet or there's no direct link.
// The class+label are computed live from the current connection state — the
// host→peer-id map is only the lookup key. This is the accurate same-LAN signal
// (enriched with WHICH lan) that peer-status overlays on cloudbox's egress-IP
// heuristic.
func (r *Rendezvous) LinkInfoForHost(host string) LinkInfo {
	if r == nil {
		return LinkInfo{}
	}
	r.mu.Lock()
	peerID := r.hostPeers[r.canonicalHostLocked(host)]
	r.mu.Unlock()
	if peerID == "" {
		return LinkInfo{}
	}
	return r.host.PeerLinkInfo(peerID)
}

// PeerIDForHost returns the libp2p peer id learned for host during rendezvous,
// or "" if none is known yet. This is the reliable host→peer-id source — the id
// the mesh actually connected with — independent of a per-call cloudbox
// peer/connect round-trip (which can momentarily return an empty id on a stale
// announce). host may be either spelling cloudbox knows — the registered name
// or the alias — and both resolve to the same peer id.
func (r *Rendezvous) PeerIDForHost(host string) string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.hostPeers[r.canonicalHostLocked(host)]
}

// CanonicalHost returns the registered name for either spelling of a paired
// host (registered name or cloudbox alias). Unknown names come back unchanged,
// so callers can use it unconditionally before a hostPeers lookup.
// HostForPeer is the reverse of PeerIDForHost: the paired host name the
// rendezvous learned for a peer id, or "" when it has not met that peer.
func (r *Rendezvous) HostForPeer(peerID string) string {
	if r == nil || peerID == "" {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for host, id := range r.hostPeers {
		if id == peerID {
			return host
		}
	}
	return ""
}

func (r *Rendezvous) CanonicalHost(host string) string {
	if r == nil {
		return host
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.canonicalHostLocked(host)
}

// canonicalHostLocked resolves a caller-supplied host name to the registered
// form hostPeers is keyed by. Order: exact registered name; registered name
// case-insensitively; alias (case-insensitively). Falls through to the input
// so an unknown name still misses the lookup honestly. Caller holds r.mu.
func (r *Rendezvous) canonicalHostLocked(host string) string {
	if host == "" {
		return host
	}
	if _, ok := r.hostPeers[host]; ok {
		return host
	}
	for registered := range r.hostPeers {
		if strings.EqualFold(registered, host) {
			return registered
		}
	}
	if registered, ok := r.aliases[strings.ToLower(host)]; ok {
		return registered
	}
	return host
}

// observePeers records, from one cloudbox peer listing, the alias → registered
// name association for every paired host that has an alias. It runs on every
// discover tick (online or not, dial outcome irrelevant) so the mapping is
// present the moment hostPeers learns the peer id under the registered name.
// A renamed alias replaces its predecessor; an alias that equals the
// registered name is a no-op. Mappings are additive across ticks — a host
// that momentarily drops out of the listing keeps its alias, matching how
// hostPeers keeps its peer id.
func (r *Rendezvous) observePeers(peers []peerstatus.Peer) {
	r.mu.Lock()
	defer r.mu.Unlock()
	owned := make(map[string]bool, len(peers))
	for _, p := range peers {
		if p.Host == "" {
			continue
		}
		if p.Owned && !p.Shared {
			owned[p.Host] = true
		}
		alias := strings.TrimSpace(p.Alias)
		if alias == "" || strings.EqualFold(alias, p.Host) {
			continue
		}
		r.aliases[strings.ToLower(alias)] = p.Host
	}
	r.ownedHosts = owned
	for pid, host := range r.ownedPeerIDs {
		if !owned[host] {
			delete(r.ownedPeerIDs, pid)
		}
	}
}

const (
	ownedRefreshGap     = 5 * time.Second
	ownedRefreshTimeout = 3 * time.Second
)

// AuthorizeForward reports whether pid belongs to an authoritative same-owner
// peer learned from peerstatus.Fetch (Owned && !Shared) and rendezvous Connect.
// On a miss, triggers at most one rate-limited, single-flight refresh so an
// owned peer that dialed before our first tick or right after a restart is not
// stranded for up to a minute. Fails closed when r is nil, the hub is
// unreachable, or the peer is not Owned && !Shared.
func (r *Rendezvous) AuthorizeForward(pid peer.ID, _ string) bool {
	if r == nil {
		return false
	}
	if r.isOwnedPeer(pid) {
		return true
	}
	r.refreshOwnedPeersOnMiss()
	return r.isOwnedPeer(pid)
}

func (r *Rendezvous) isOwnedPeer(pid peer.ID) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	host, ok := r.ownedPeerIDs[pid]
	return ok && r.ownedHosts[host]
}

func (r *Rendezvous) refreshOwnedPeersOnMiss() {
	if r.cloudboxURL == "" || r.accessToken == "" || r.signal == nil {
		return
	}
	r.ownedRefreshMu.Lock()
	if ch := r.ownedRefreshing; ch != nil {
		r.ownedRefreshMu.Unlock()
		<-ch
		return
	}
	if !r.lastOwnedRefreshAt.IsZero() && time.Since(r.lastOwnedRefreshAt) < ownedRefreshGap {
		r.ownedRefreshMu.Unlock()
		return
	}
	ch := make(chan struct{})
	r.ownedRefreshing = ch
	r.lastOwnedRefreshAt = time.Now()
	r.ownedRefreshMu.Unlock()

	defer func() {
		r.ownedRefreshMu.Lock()
		r.ownedRefreshing = nil
		close(ch)
		r.ownedRefreshMu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), ownedRefreshTimeout)
	defer cancel()
	peers, err := peerstatus.Fetch(ctx, r.cloudboxURL, r.accessToken, r.hc)
	if err != nil {
		r.log.Debug("mesh: on-demand owned-peer fetch failed", "err", err)
		return
	}
	r.observePeers(peers)
	for _, p := range peers {
		if p.Host == r.agentName || !p.Online || !p.Owned || p.Shared {
			continue
		}
		tgt, err := r.signal.Connect(ctx, r.agentName, p.Host)
		if err != nil {
			r.log.Debug("mesh: on-demand connect-signal failed", "peer", p.Host, "err", err)
			continue
		}
		r.rememberOwnedPeer(p.Host, tgt.Peer.PeerID)
	}
}

// rememberOwnedPeer records a peer ID resolved via discoverAndDial for a host
// listed as Owned && !Shared by peerstatus.Fetch.
func (r *Rendezvous) rememberOwnedPeer(host, peerID string) {
	if host == "" || peerID == "" {
		return
	}
	pid, err := peer.Decode(peerID)
	if err != nil {
		return
	}
	r.mu.Lock()
	if r.ownedHosts[host] {
		r.ownedPeerIDs[pid] = host
	}
	r.mu.Unlock()
}

// rememberPeer records the host→peer-id association learned during a tick.
func (r *Rendezvous) rememberPeer(host, peerID string) {
	if host == "" || peerID == "" {
		return
	}
	r.mu.Lock()
	r.hostPeers[host] = peerID
	r.mu.Unlock()
}

// Run announces + discovers on a timer until ctx is cancelled.
func (r *Rendezvous) Run(ctx context.Context) error {
	// Settle so the host has computed its reachable addresses (interface
	// expansion + the first AutoNAT/identify observations).
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(5 * time.Second):
	}
	r.tick(ctx)
	// Active reconnect sweep — a faster (~30s, jittered) force-dialing recovery
	// loop for owned/shared peers libp2p reports disconnected. Complements the
	// slower announce/discover tick and mDNS: it re-resolves fresh candidate
	// addrs and force-dials, so a same-LAN pair that dropped after a restart
	// reconnects without operator action. Joined before Run returns.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); r.reconnectSweep(ctx) }()
	defer wg.Wait()
	t := time.NewTicker(r.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
			r.tick(ctx)
		}
	}
}

// Reconnect-sweep cadence: faster than the 60s announce/discover tick so a
// dropped link recovers quickly, jittered so a fleet-wide restart doesn't
// synchronize every host's sweep onto the same instant.
const (
	sweepInterval = 30 * time.Second
	sweepJitter   = 10 * time.Second

	// Per-peer reconnect-sweep backoff bounds. A peer's re-dial interval starts
	// at sweepBackoffMin and doubles each time it's re-dialed soon after the last
	// attempt (flapping/failing), capped at sweepBackoffMax; it resets to the min
	// once the peer has stayed connected long enough that the sweep didn't touch
	// it for > 3× its current backoff.
	sweepBackoffMin = 30 * time.Second
	sweepBackoffMax = 10 * time.Minute
)

// sweepEligible reports whether the reconnect sweep may dial this peer now. A
// peer with no backoff record yet is always eligible; otherwise it's eligible
// only once its nextEligible instant has passed.
func (r *Rendezvous) sweepEligible(pid peer.ID, now time.Time) bool {
	r.dialMu.Lock()
	defer r.dialMu.Unlock()
	st := r.dialState[pid]
	if st == nil {
		return true
	}
	return !now.Before(st.nextEligible)
}

// noteDial records a sweep dial attempt against a peer and advances its backoff.
// A fresh peer starts at sweepBackoffMin. A peer re-dialed soon after its last
// attempt (within 3× its current backoff) is treated as flapping/failing and its
// backoff doubles (capped at sweepBackoffMax); a peer that stayed connected long
// enough that the sweep left it alone for > 3× its backoff resets to the min.
func (r *Rendezvous) noteDial(pid peer.ID, now time.Time) {
	r.dialMu.Lock()
	defer r.dialMu.Unlock()
	st := r.dialState[pid]
	if st == nil {
		r.dialState[pid] = &peerDial{
			backoff:      sweepBackoffMin,
			lastDialAt:   now,
			nextEligible: now.Add(sweepBackoffMin),
		}
		return
	}
	if now.Sub(st.lastDialAt) > 3*st.backoff {
		st.backoff = sweepBackoffMin
	} else {
		st.backoff = min(st.backoff*2, sweepBackoffMax)
	}
	st.lastDialAt = now
	st.nextEligible = now.Add(st.backoff)
}

// reconnectSweep runs sweepOnce on a jittered ~30s cadence until ctx cancels.
func (r *Rendezvous) reconnectSweep(ctx context.Context) {
	for {
		wait := sweepInterval + rand.N(sweepJitter)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		r.sweepOnce(ctx)
		r.wakeChatOutbox()
	}
}

// redialTarget is one owned/shared peer the sweep should attempt to reconnect.
type redialTarget struct {
	Host   string
	PeerID string
}

// peersToRedial selects, from the known host→peer-id map, the peers that are
// NOT currently connected — the redial candidates. Pure over the connectedness
// lookup (so it is unit-testable without a live swarm) and deterministically
// ordered by host so a sweep is reproducible.
func peersToRedial(hostPeers map[string]string, connected func(peerID string) bool) []redialTarget {
	out := make([]redialTarget, 0, len(hostPeers))
	for host, pid := range hostPeers {
		if host == "" || pid == "" {
			continue
		}
		if connected(pid) {
			continue
		}
		out = append(out, redialTarget{Host: host, PeerID: pid})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Host < out[j].Host })
	return out
}

// connectedByID reports whether libp2p currently holds any connection to the
// peer id (an undecodable id is treated as connected, i.e. skipped).
func (r *Rendezvous) connectedByID(peerID string) bool {
	pid, err := peer.Decode(peerID)
	if err != nil {
		return true
	}
	return r.host.LibP2PHost().Network().Connectedness(pid) == network.Connected
}

// snapshotHostPeers copies the host→peer-id map under the lock.
func (r *Rendezvous) snapshotHostPeers() map[string]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]string, len(r.hostPeers))
	for h, p := range r.hostPeers {
		out[h] = p
	}
	return out
}

// sweepOnce redials every known owned/shared peer that is currently
// disconnected. The peer set is what the announce/discover tick has learned
// (r.hostPeers); the tick keeps discovering new peers, the sweep keeps the
// known ones connected. One sweep at a time (Run calls it serially); every
// error just logs and continues — a sweep must never disturb healthy links.
func (r *Rendezvous) sweepOnce(ctx context.Context) {
	snapshot := r.snapshotHostPeers()
	r.observePeerLinks(snapshot, r.connectedByID)
	if len(snapshot) == 0 {
		return
	}
	for _, t := range peersToRedial(snapshot, r.connectedByID) {
		select {
		case <-ctx.Done():
			return
		default:
		}
		r.redialPeer(ctx, t)
	}
}

func (r *Rendezvous) observePeerLinks(peers map[string]string, connected func(string) bool) {
	now := make(map[string]bool, len(peers))
	for _, id := range peers {
		if id == "" {
			continue
		}
		if _, seen := now[id]; seen {
			continue
		}
		previous, known := r.observedLinks[id]
		current := connected(id)
		if !known && !current {
			continue // First discovery has yet to establish a link.
		}
		if known && previous && !current {
			recovery.Record("mesh", "down", "peer_disconnected")
		} else if known && !previous && current {
			recovery.Record("mesh", "recovered", "peer_disconnected")
		}
		now[id] = current
	}
	r.observedLinks = now
}

// redialPeer re-resolves fresh candidate addrs for one disconnected peer via
// the rendezvous (cloudbox), merges them with any peerstore/mDNS-cached addrs,
// clears dial backoff, and force-dials directly. Best-effort throughout — a
// failed resolve still tries cached addrs; a failed dial just logs.
func (r *Rendezvous) redialPeer(ctx context.Context, t redialTarget) {
	pid, err := peer.Decode(t.PeerID)
	if err != nil {
		return
	}
	h := r.host.LibP2PHost()
	if pid == h.ID() {
		return
	}
	// Per-peer backoff: a peer still inside its backoff window is skipped with
	// zero work; each attempt advances its window (grows on flap, resets after a
	// long stable stretch).
	now := time.Now()
	if !r.sweepEligible(pid, now) {
		return
	}
	r.noteDial(pid, now)
	// Re-resolve fresh candidates from cloudbox (best-effort). This is the same
	// resolve the discover tick uses; here it feeds the peerstore before a
	// force-dial rather than a plain Connect.
	if tgt, rerr := r.signal.Connect(ctx, r.agentName, t.Host); rerr == nil {
		if tgt.Peer.PeerID != "" {
			r.rememberPeer(t.Host, tgt.Peer.PeerID)
		}
		if fresh := parseMultiaddrs(tgt.Peer.Candidates); len(fresh) > 0 {
			h.Peerstore().AddAddrs(pid, fresh, peerstore.TempAddrTTL)
		}
	} else {
		r.log.Debug("mesh sweep: resolve failed", "peer", t.Host, "err", rerr)
	}
	// Union of fresh + previously-cached (peerstore/mDNS) addrs.
	addrs := h.Peerstore().Addrs(pid)
	if len(addrs) == 0 {
		r.log.Debug("mesh sweep: no candidate addrs", "peer", t.Host)
		return
	}
	if sw, ok := h.Network().(*swarm.Swarm); ok {
		sw.Backoff().Clear(pid)
	}
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	dctx = network.WithForceDirectDial(dctx, "mesh-reconnect-sweep")
	if err := h.Connect(dctx, peer.AddrInfo{ID: pid, Addrs: addrs}); err != nil {
		r.log.Debug("mesh sweep: redial failed", "peer", t.Host, "err", err)
		return
	}
	r.log.Info("mesh sweep: reconnected peer", "peer", t.Host, "direct", r.host.HasDirectConn(t.PeerID))
}

func (r *Rendezvous) tick(ctx context.Context) {
	r.announce(ctx)
	r.discoverAndDial(ctx)
	r.drainInbox(ctx)
	r.wakeChatOutbox()
}

// announce publishes this host's peer id + dialable multiaddrs + exposed mesh
// service names (the service registry) to cloudbox.
func (r *Rendezvous) announce(ctx context.Context) {
	if len(r.host.dialableAddrs()) == 0 {
		return
	}
	addrs := r.announceCandidates()
	// Advertise the forwarder's exposed service names so peers can resolve
	// them by name. Non-nil (even empty) so the registry tracks the current set.
	exposed := r.host.Forwarder().Snapshot().Exposed
	services := make([]string, 0, len(exposed))
	for name := range exposed {
		services = append(services, name)
	}
	sort.Strings(services)
	if err := r.signal.Announce(ctx, r.agentName, r.host.PeerID(), addrs, services); err != nil {
		r.log.Debug("mesh: announce failed", "err", err)
	}
}

// discoverAndDial fetches the paired-host list and dials each online peer via a
// Connect-signal (which also enqueues a reciprocal notice for the peer).
func (r *Rendezvous) discoverAndDial(ctx context.Context) {
	peers, err := peerstatus.Fetch(ctx, r.cloudboxURL, r.accessToken, r.hc)
	if err != nil {
		r.log.Debug("mesh: peer list fetch failed", "err", err)
		return
	}
	// The listing carries both spellings of every host; remember the alias
	// so hostname-keyed lookups (reach / peer-status / shard) resolve either.
	r.observePeers(peers)
	for _, p := range peers {
		if p.Host == r.agentName || !p.Online {
			continue
		}
		tgt, err := r.signal.Connect(ctx, r.agentName, p.Host)
		if err != nil {
			r.log.Debug("mesh: connect-signal failed", "peer", p.Host, "err", err)
			continue
		}
		if p.Owned && !p.Shared {
			r.rememberOwnedPeer(p.Host, tgt.Peer.PeerID)
		}
		r.dial(ctx, tgt.Peer.PeerID, tgt.Peer.Candidates, p.Host)
	}
}

// drainInbox dials back peers that requested a rendezvous — the source side of
// a DCUtR hole-punch, so both ends dial simultaneously.
func (r *Rendezvous) drainInbox(ctx context.Context) {
	box, err := r.signal.Inbox(ctx, r.agentName)
	if err != nil {
		r.log.Debug("mesh: inbox failed", "err", err)
		return
	}
	for _, n := range box {
		r.dial(ctx, n.FromPeerID, n.FromCandidates, n.FromHost)
	}
}

// dial adds the peer's addrs to the peerstore and opens a connection; libp2p
// upgrades to a direct hole-punched link when the path allows.
func (r *Rendezvous) dial(ctx context.Context, peerID string, addrs []string, label string) {
	if peerID == "" || len(addrs) == 0 {
		return
	}
	pid, err := peer.Decode(peerID)
	if err != nil {
		r.log.Debug("mesh: bad peer id", "peer", label, "err", err)
		return
	}
	h := r.host.LibP2PHost()
	if pid == h.ID() {
		return // ourselves
	}
	// Record host→peer-id (regardless of dial outcome) so peer-status can ask
	// for this host's live link class even when the link is currently relayed.
	r.rememberPeer(label, peerID)
	maddrs := parseMultiaddrs(addrs)
	if len(maddrs) == 0 {
		return
	}
	h.Peerstore().AddAddrs(pid, maddrs, peerstore.TempAddrTTL)
	dctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	// Plain Connect is a no-op when ANY connection exists — including a relayed
	// one. If we're connected ONLY via the cloudbox relay (no direct link), force
	// a direct dial to upgrade: otherwise a same-LAN peer stays stranded on the
	// slow relay and shard discovery (which requires a direct lan/tp link) drops
	// it. ForceDirectDial makes the swarm dial the peer's direct addrs, skipping
	// relay; once a direct link exists HasDirectConn is true and this path is
	// skipped, and a genuinely-remote peer simply keeps failing the upgrade and
	// stays on the relay — so nothing healthy is disturbed.
	if h.Network().Connectedness(pid) == network.Connected && !r.host.HasDirectConn(peerID) {
		dctx = network.WithForceDirectDial(dctx, "mesh-direct-upgrade")
	}
	if err := h.Connect(dctx, peer.AddrInfo{ID: pid, Addrs: maddrs}); err != nil {
		r.log.Debug("mesh: dial failed", "peer", label, "err", err)
		return
	}
	r.log.Info("mesh: connected to peer", "peer", label, "peer_id", peerID, "direct", r.host.HasDirectConn(peerID))
}

// parseMultiaddrs turns candidate multiaddr strings into multiaddrs, dropping
// malformed entries. Shared by the discover dial and the reconnect sweep.
func parseMultiaddrs(addrs []string) []ma.Multiaddr {
	out := make([]ma.Multiaddr, 0, len(addrs))
	for _, a := range addrs {
		m, err := ma.NewMultiaddr(strings.TrimSpace(a))
		if err != nil {
			continue
		}
		out = append(out, m)
	}
	return out
}
