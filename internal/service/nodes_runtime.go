package service

import (
	"sync"

	"github.com/kereal/rs8kvn_bot/internal/database"
)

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
}

// NewNodeRuntime builds a registry from the startup snapshot.
func NewNodeRuntime(nodes []database.Node, clients NodeClients) *NodeRuntime {
	r := &NodeRuntime{}
	r.Store(nodes, clients)

	return r
}

// Store replaces the runtime snapshot atomically. Both slices are copied so the
// caller can keep mutating its own values after the call.
func (r *NodeRuntime) Store(nodes []database.Node, clients NodeClients) {
	nodeCopy := make([]database.Node, len(nodes))
	copy(nodeCopy, nodes)

	clientCopy := make(NodeClients, len(clients))
	for id, access := range clients {
		clientCopy[id] = access
	}

	r.mu.Lock()
	r.nodes = nodeCopy
	r.clients = clientCopy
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
