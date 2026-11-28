package service

import (
	"sync"

	"github.com/kereal/rs8kvn_bot/internal/database"
	"github.com/kereal/rs8kvn_bot/internal/vpn"
)

// RemovalClients holds the provisioning clients used ONLY for removing VPN
// clients, keyed by node ID. Unlike NodeClients it covers every configured
// node, including inactive ones: an inactive node is out of provisioning (no
// adds/updates), but its server may still serve already-provisioned clients —
// revoke must reach it, otherwise /sub answers 404 while the imported profile
// keeps working.
type RemovalClients map[uint]vpn.Client

// NodeRuntime is the live node configuration shared by every consumer of the
// provisioning path: SubscriptionService, SyncService and the admin panel.
//
// The runtime registry used to be a pair of plain fields built once at startup,
// so an admin edit (host, token, inbound_ids, is_active) only took effect after
// a restart. NodeRuntime keeps the pair behind an RWMutex and swaps whole
// snapshots: readers get a copy, so no goroutine can observe a half-updated map
// and no caller can mutate the shared state by accident.
type NodeRuntime struct {
	mu      sync.RWMutex
	nodes   []database.Node
	clients NodeClients
	// removal — клиенты удаления для всех нод, включая отключённые (см.
	// RemovalClients). Свапается атомарно с nodes/clients.
	removal RemovalClients
}

// NewNodeRuntime builds a registry from the startup snapshot. removal may be
// nil (no node reachable for removal): removal then degrades to the
// legacy drop-binding behaviour.
func NewNodeRuntime(nodes []database.Node, clients NodeClients, removal RemovalClients) *NodeRuntime {
	r := &NodeRuntime{}
	r.Store(nodes, clients, removal)

	return r
}

// Store replaces the runtime snapshot atomically. Both slices are copied so the
// caller can keep mutating its own values after the call.
func (r *NodeRuntime) Store(nodes []database.Node, clients NodeClients, removal RemovalClients) {
	nodeCopy := make([]database.Node, len(nodes))
	copy(nodeCopy, nodes)

	clientCopy := make(NodeClients, len(clients))
	for id, access := range clients {
		clientCopy[id] = access
	}

	removalCopy := make(RemovalClients, len(removal))
	for id, access := range removal {
		removalCopy[id] = access
	}

	r.mu.Lock()
	r.nodes = nodeCopy
	r.clients = clientCopy
	r.removal = removalCopy
	r.mu.Unlock()
}

// Snapshot returns a copy of the current nodes and clients. Copying is cheap
// (a handful of nodes) and keeps the caller independent of later swaps.
func (r *NodeRuntime) Snapshot() ([]database.Node, NodeClients) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	nodes := make([]database.Node, len(r.nodes))
	copy(nodes, r.nodes)

	clients := make(NodeClients, len(r.clients))
	for id, access := range r.clients {
		clients[id] = access
	}

	return nodes, clients
}

// SnapshotRemoval returns a copy of the removal-only client registry. Unlike
// Snapshot it is a separate lock acquisition: removal clients are consulted
// only on deprovisioning paths, which must not block on the provisioning
// snapshot and vice versa.
func (r *NodeRuntime) SnapshotRemoval() RemovalClients {
	r.mu.RLock()
	defer r.mu.RUnlock()

	removal := make(RemovalClients, len(r.removal))
	for id, access := range r.removal {
		removal[id] = access
	}

	return removal
}
