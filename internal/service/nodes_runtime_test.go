package service

import (
	"context"
	"sync"
	"testing"

	"github.com/kereal/rs8kvn_bot/internal/database"
	"github.com/kereal/rs8kvn_bot/internal/testutil"
	"github.com/kereal/rs8kvn_bot/internal/vpn"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNodeRuntime_SnapshotIsIsolated(t *testing.T) {
	t.Parallel()

	node := database.Node{ID: 1, Name: "a", Host: "http://a:1", IsActive: true}
	clients := NodeClients{1: NodeAccess{Provision: &mockVPNClient{}}}

	runtime := NewNodeRuntime([]database.Node{node}, clients, nil)

	nodes, snapshot := runtime.Snapshot()
	require.Len(t, nodes, 1)
	require.Contains(t, snapshot, uint(1))

	// A caller mutating its copy must not affect the registry.
	nodes[0].Host = "http://evil"
	delete(snapshot, 1)

	again, againClients := runtime.Snapshot()
	assert.Equal(t, "http://a:1", again[0].Host)
	assert.Contains(t, againClients, uint(1))

	// Store replaces the snapshot wholesale.
	runtime.Store([]database.Node{{ID: 2, Name: "b"}}, NodeClients{2: NodeAccess{}}, nil)

	nodes, snapshot = runtime.Snapshot()
	require.Len(t, nodes, 1)
	assert.Equal(t, uint(2), nodes[0].ID)
	assert.NotContains(t, snapshot, uint(1))
	assert.Contains(t, snapshot, uint(2))
}

// Snapshot must stay race-free while the panel swaps the registry, and readers
// must always observe a complete configuration (nodes and clients together).
func TestNodeRuntime_ConcurrentSwap(t *testing.T) {
	t.Parallel()

	runtime := NewNodeRuntime(
		[]database.Node{{ID: 1, Name: "a", Host: "http://a:1", IsActive: true}},
		NodeClients{1: NodeAccess{Provision: &mockVPNClient{}}},
		nil,
	)

	var wg sync.WaitGroup

	for i := range 4 {
		wg.Add(1)

		go func(gen int) {
			defer wg.Done()

			for range 50 {
				id := uint(gen%2 + 1)
				runtime.Store(
					[]database.Node{{ID: id, Name: "n", Host: "http://n:1", IsActive: true}},
					NodeClients{id: NodeAccess{Provision: &mockVPNClient{}}},
					nil,
				)
			}
		}(i)
	}

	for range 4 {
		wg.Add(1)

		go func() {
			defer wg.Done()

			for range 50 {
				nodes, clients := runtime.Snapshot()
				if len(nodes) == 1 {
					_, ok := clients.Provision(nodes[0].ID)
					assert.True(t, ok, "nodes and clients swapped atomically")
				}
			}
		}()
	}

	wg.Wait()
}

// The services must resolve provisioners from the live registry, not from the
// startup snapshot: that is what makes an admin edit effective without restart.
func TestSyncService_UsesRuntimeSnapshot(t *testing.T) {
	t.Parallel()

	startupClient := &mockVPNClient{}
	svc := NewSyncService(testutil.NewServiceStoreFake(), NodeClients{1: NodeAccess{Provision: startupClient}}, nil)

	svc.SetNodeRuntime(NewNodeRuntime(nil, NodeClients{}, nil))

	_, ok := svc.nodeClients().Provision(1)
	assert.False(t, ok, "startup clients must be ignored once the registry is attached")

	liveClient := &mockVPNClient{}
	svc.runtime.Store(
		[]database.Node{{ID: 2, Name: "live", Host: "http://live", IsActive: true}},
		NodeClients{2: NodeAccess{Provision: liveClient}},
		nil,
	)

	got, ok := svc.nodeClients().Provision(2)
	require.True(t, ok)
	assert.Same(t, liveClient, got)

	require.NoError(t, got.CreateSubscription(context.Background(), vpn.SubscriptionProvision{ClientID: "c-1"}))
	assert.True(t, liveClient.createCalled)
}
