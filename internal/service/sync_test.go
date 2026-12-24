package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"testing"
	"time"

	"github.com/kereal/rs8kvn_bot/internal/config"
	"github.com/kereal/rs8kvn_bot/internal/database"
	"github.com/kereal/rs8kvn_bot/internal/interfaces"
	"github.com/kereal/rs8kvn_bot/internal/testutil"
	"github.com/kereal/rs8kvn_bot/internal/utils"
	"github.com/kereal/rs8kvn_bot/internal/vpn"
	"github.com/kereal/rs8kvn_bot/internal/xui"
	"github.com/mattn/go-sqlite3"
	"gorm.io/gorm"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type mockVPNClient struct {
	createCalled       bool
	deleteCalled       bool
	updateCalled       bool
	resetTrafficCalled bool
	resetTrafficCalls  int
	createError        error
	deleteError        error
	updateError        error
	resetTrafficError  error
	resetTrafficBlock  bool // ResetTraffic ждёт истечения переданного ctx
	createProvision    vpn.SubscriptionProvision
	deleteProvision    vpn.SubscriptionProvision
	updateProvision    vpn.SubscriptionProvision
}

func (m *mockVPNClient) CreateSubscription(ctx context.Context, provision vpn.SubscriptionProvision) error {
	m.createCalled = true
	m.createProvision = provision

	return m.createError
}

func (m *mockVPNClient) UpdateSubscription(ctx context.Context, provision vpn.SubscriptionProvision) error {
	m.updateCalled = true
	m.updateProvision = provision

	return m.updateError
}

func (m *mockVPNClient) DeleteSubscription(ctx context.Context, provision vpn.SubscriptionProvision) error {
	m.deleteCalled = true
	m.deleteProvision = provision

	return m.deleteError
}

func (m *mockVPNClient) ResetTraffic(ctx context.Context, _ vpn.SubscriptionProvision) error {
	m.resetTrafficCalled = true
	m.resetTrafficCalls++

	if m.resetTrafficBlock {
		<-ctx.Done()
		return ctx.Err()
	}

	return m.resetTrafficError
}

func (m *mockVPNClient) Close() error {
	return nil
}

func newTestSyncService(t *testing.T, db interfaces.SyncStore, nodes []database.Node) *SyncService {
	t.Helper()

	clients := make(NodeClients)
	for _, n := range nodes {
		clients[n.ID] = NodeAccess{Provision: &mockVPNClient{}}
	}

	return NewSyncService(db, clients, nodes)
}

// failActiveMarkStore wraps a real SyncStore and injects a one-shot failure of
// the mark-active write, so tests can exercise a successful one-time traffic
// reset followed by a failed status transition and a subsequent retry.
type failActiveMarkStore struct {
	interfaces.SyncStore

	failNextActiveWrite bool
}

func (s *failActiveMarkStore) UpdateSubscriptionNodeStatus(ctx context.Context, subID, nodeID uint, status database.SyncStatus) error {
	if s.failNextActiveWrite && status == database.SyncStatusActive {
		return errors.New("mark active write failed (injected)")
	}

	return s.SyncStore.UpdateSubscriptionNodeStatus(ctx, subID, nodeID, status)
}

func TestSyncService_ReconcilePlanNodes_AddMissing(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-recalc", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node1 := &database.Node{Name: "rec-node-1", IsActive: true, Host: "http://r1", APIToken: "t1", InboundIDs: `[1]`}
	node2 := &database.Node{Name: "rec-node-2", IsActive: true, Host: "http://r2", APIToken: "t2", InboundIDs: `[1]`}
	node3 := &database.Node{Name: "rec-node-3", IsActive: false, Host: "http://r3", APIToken: "t3", InboundIDs: `[1]`}

	require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node2).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node3).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Model(node3).Update("is_active", false).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node1.ID}).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node2.ID}).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node3.ID}).Error)

	sub := &database.Subscription{
		TelegramID:     1111,
		Username:       "recuser",
		ClientID:       "c-rec",
		SubscriptionID: "s-rec",
		Status:         "active",
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: database.SyncStatusActive}))

	svc := newTestSyncService(t, db, []database.Node{*node1, *node2, *node3})
	require.NoError(t, svc.ReconcilePlanNodes(ctx, sub.ID))

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	assert.Len(t, rows, 2)

	statusMap := make(map[uint]database.SyncStatus)
	for _, r := range rows {
		statusMap[r.NodeID] = r.Status
	}

	assert.Equal(t, database.SyncStatusActive, statusMap[node1.ID])
	assert.Equal(t, database.SyncStatusPendingAdd, statusMap[node2.ID])
	assert.Empty(t, statusMap[node3.ID])
}

func TestSyncService_ReconcilePlanNodes_ContinuesAfterNodeFailure(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	firstErr := errors.New("node one upsert failed")
	processed := make([]uint, 0, 2)

	db := testutil.NewServiceStoreFake()
	db.GetByIDFunc = func(context.Context, uint) (*database.Subscription, error) {
		return &database.Subscription{ID: 42, PlanID: 7}, nil
	}
	db.GetNodesByPlanIDFunc = func(context.Context, uint) ([]database.Node, error) {
		return []database.Node{
			{ID: 1, IsActive: true},
			{ID: 2, IsActive: true},
		}, nil
	}
	db.GetBySubscriptionIDFunc = func(context.Context, uint) ([]database.SubscriptionNode, error) {
		return nil, nil
	}
	db.UpsertSubscriptionNodeFunc = func(_ context.Context, sn *database.SubscriptionNode) error {
		processed = append(processed, sn.NodeID)
		if sn.NodeID == 1 {
			return firstErr
		}

		return nil
	}

	svc := NewSyncService(db, nil, nil)

	err := svc.ReconcilePlanNodes(ctx, 42)
	require.Error(t, err)
	assert.ErrorIs(t, err, firstErr)
	assert.Equal(t, []uint{1, 2}, processed, "a failed node must not prevent the next node from reconciling")
}

func TestSyncService_ReconcilePlanNodes_RemoveExtra(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-recalc-rm", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node1 := &database.Node{Name: "recrm-1", IsActive: true, Host: "http://rr1", APIToken: "t1", InboundIDs: `[1]`}
	node2 := &database.Node{Name: "recrm-2", IsActive: false, Host: "http://rr2", APIToken: "t2", InboundIDs: `[1]`}

	require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node2).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node1.ID}).Error)

	sub := &database.Subscription{
		TelegramID:     2222,
		Username:       "recrmuser",
		ClientID:       "c-recrm",
		SubscriptionID: "s-recrm",
		Status:         "active",
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: database.SyncStatusActive}))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node2.ID, Status: database.SyncStatusActive}))

	svc := newTestSyncService(t, db, []database.Node{*node1})
	require.NoError(t, svc.ReconcilePlanNodes(ctx, sub.ID))

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	assert.Len(t, rows, 2)

	statusMap := make(map[uint]database.SyncStatus)
	for _, row := range rows {
		statusMap[row.NodeID] = row.Status
	}

	assert.Equal(t, database.SyncStatusActive, statusMap[node1.ID])
	assert.Equal(t, database.SyncStatusPendingRemove, statusMap[node2.ID])
}

func TestSyncService_SyncNodes_SkipsUnknownNodeType(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-unknown-type", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	unknownNode := &database.Node{Name: "unknown-node", Type: database.NodeType("unknown"), IsActive: true, Host: "http://unknown", APIToken: "token", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(unknownNode).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: unknownNode.ID}).Error)

	sub := &database.Subscription{
		TelegramID:     9999,
		Username:       "unknowntype",
		ClientID:       "c-unknowntype",
		SubscriptionID: "s-unknowntype",
		Status:         "active",
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: unknownNode.ID, Status: database.SyncStatusPendingAdd}))

	svc := NewSyncService(db, NodeClients{}, []database.Node{*unknownNode})

	err = svc.SyncSubscription(ctx, sub.ID)
	require.NoError(t, err, "unknown node type should be skipped without error")

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	assert.Len(t, rows, 1)
	assert.Equal(t, database.SyncStatusPendingAdd, rows[0].Status, "unknown node type record should remain pending")
	assert.Greater(t, rows[0].RetryCount, 0, "unknown node type should schedule retry")
	assert.NotNil(t, rows[0].RetryAt, "retry_at should be set")
	assert.NotNil(t, rows[0].LastError, "last_error should be set")
}

func TestSyncService_SyncNodes_FetchType_PendingAddBecomesActive(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-fetch", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	fetchNode := &database.Node{Name: "fetch-node", Type: database.NodeTypeFetch, IsActive: true, Host: "http://fetch", APIToken: "token", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(fetchNode).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: fetchNode.ID}).Error)

	sub := &database.Subscription{
		TelegramID:     8888,
		Username:       "fetchuser",
		ClientID:       "c-fetch",
		SubscriptionID: "s-fetch",
		Status:         "active",
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: fetchNode.ID, Status: database.SyncStatusPendingAdd}))

	fetchClient := vpn.NewFetchClient()
	svc := NewSyncService(db, NodeClients{fetchNode.ID: {Provision: fetchClient}}, []database.Node{*fetchNode})

	err = svc.SyncSubscription(ctx, sub.ID)
	require.NoError(t, err)

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	assert.Len(t, rows, 1)
	assert.Equal(t, database.SyncStatusActive, rows[0].Status, "fetch node pending_add should become active via no-op CreateSubscription")
	assert.Equal(t, 0, rows[0].RetryCount, "no retry expected for no-op fetch client")
}

func TestSyncService_ReconcilePlanNodes_ReactivatePendingRemove(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-recalc-react", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node1 := &database.Node{Name: "react-1", IsActive: true, Host: "http://rt1", APIToken: "t1", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node1.ID}).Error)

	sub := &database.Subscription{
		TelegramID:     4444,
		Username:       "reactuser",
		ClientID:       "c-react",
		SubscriptionID: "s-react",
		Status:         "active",
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: database.SyncStatusPendingRemove}))

	svc := newTestSyncService(t, db, []database.Node{*node1})
	require.NoError(t, svc.ReconcilePlanNodes(ctx, sub.ID))

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	assert.Len(t, rows, 1)
	assert.Equal(t, database.SyncStatusPendingAdd, rows[0].Status)
}

func TestSyncService_ReconcilePlanNodes_RemovesStalePendingAdd(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-recalc-stale", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node1 := &database.Node{Name: "stale-1", IsActive: true, Host: "http://st1", APIToken: "t1", InboundIDs: `[1]`}
	node2 := &database.Node{Name: "stale-2", IsActive: true, Host: "http://st2", APIToken: "t2", InboundIDs: `[1]`}

	require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node2).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node1.ID}).Error)

	sub := &database.Subscription{
		TelegramID:     4545,
		Username:       "staleuser",
		ClientID:       "c-stale",
		SubscriptionID: "s-stale",
		Status:         "active",
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: database.SyncStatusActive}))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node2.ID, Status: database.SyncStatusPendingAdd}))

	svc := newTestSyncService(t, db, []database.Node{*node1, *node2})
	require.NoError(t, svc.ReconcilePlanNodes(ctx, sub.ID))

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	assert.Len(t, rows, 2)
	assert.Equal(t, node1.ID, rows[0].NodeID)
	assert.Equal(t, database.SyncStatusActive, rows[0].Status)
	assert.Equal(t, node2.ID, rows[1].NodeID)
	assert.Equal(t, database.SyncStatusPendingRemove, rows[1].Status)
}

func TestSyncService_ReconcilePlanNodes_PlanChange_KeepsActiveWhenSamePlan(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	planFree := &database.Plan{Name: "test-plan-keep-free", DevicesLimit: 1, TrafficLimit: 1024}
	planPremium := &database.Plan{Name: "test-plan-keep-premium", DevicesLimit: 1, TrafficLimit: 0}

	require.NoError(t, db.GetDB().WithContext(ctx).Create(planFree).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(planPremium).Error)

	node1 := &database.Node{Name: "plan-keep-node", IsActive: true, Host: "http://pk1", APIToken: "tpk", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: planPremium.ID, NodeID: node1.ID}).Error)

	sub := &database.Subscription{
		TelegramID:     8888,
		Username:       "plankeepuser",
		ClientID:       "c-plankeep",
		SubscriptionID: "s-plankeep",
		Status:         "active",
		PlanID:         planPremium.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: database.SyncStatusActive}))

	svc := newTestSyncService(t, db, []database.Node{*node1})
	require.NoError(t, svc.ReconcilePlanNodes(ctx, sub.ID))

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, database.SyncStatusActive, rows[0].Status, "active node should stay active when still in the current plan")
}

func TestSyncService_SyncSubscription_PendingAdd(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-sync-add", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node1 := &database.Node{Name: "sync-add-node", IsActive: true, Host: "http://sa", APIToken: "ta", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node1.ID}).Error)

	sub := &database.Subscription{
		TelegramID:     5555,
		Username:       "syncadduser",
		ClientID:       "c-syncadd",
		SubscriptionID: "s-syncadd",
		Status:         "active",
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: database.SyncStatusPendingAdd}))

	mockVPN := &mockVPNClient{}
	clients := NodeClients{node1.ID: {Provision: mockVPN}}
	svc := NewSyncService(db, clients, []database.Node{*node1})

	require.NoError(t, svc.SyncSubscription(ctx, sub.ID))

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	assert.Len(t, rows, 1)
	assert.Equal(t, database.SyncStatusActive, rows[0].Status)
	assert.True(t, mockVPN.createCalled, "CreateSubscription should be called on the VPN client")
	assert.True(t, mockVPN.updateCalled, "UpdateSubscription must apply the provision after create (panel v3.13 skips an existing inbound client silently)")
	assert.Equal(t, sub.ClientID, mockVPN.createProvision.ClientID)
	assert.Equal(t, sub.SubscriptionID, mockVPN.createProvision.SubID)
	assert.Equal(t, int64(1024), mockVPN.createProvision.TrafficBytes)
	assert.Equal(t, XUIEmail(sub.Username, sub.TelegramID), mockVPN.createProvision.Username)
	assert.Equal(t, mockVPN.createProvision, mockVPN.updateProvision)
	assert.True(t, mockVPN.resetTrafficCalled, "stale traffic counter from the previous plan must be reset")
}

func TestSyncService_SyncSubscription_PendingAdd_UnlimitedPlan(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-sync-add-unlimited", DevicesLimit: 1, TrafficLimit: 0}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node1 := &database.Node{Name: "sync-add-unlimited-node", IsActive: true, Host: "http://sa", APIToken: "ta", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node1.ID}).Error)

	sub := &database.Subscription{
		TelegramID:     5556,
		Username:       "syncaddunlimited",
		ClientID:       "c-syncadd-unlimited",
		SubscriptionID: "s-syncadd-unlimited",
		Status:         "active",
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: database.SyncStatusPendingAdd}))

	mockVPN := &mockVPNClient{}
	clients := NodeClients{node1.ID: {Provision: mockVPN}}
	svc := NewSyncService(db, clients, []database.Node{*node1})

	require.NoError(t, svc.SyncSubscription(ctx, sub.ID))

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	assert.Len(t, rows, 1)
	assert.Equal(t, database.SyncStatusActive, rows[0].Status)
	assert.True(t, mockVPN.createCalled, "CreateSubscription should be called on the VPN client")
	assert.Equal(t, int64(0), mockVPN.createProvision.TrafficBytes)
	assert.Equal(t, 0, mockVPN.createProvision.ResetDays, "ResetDays must be 0 for unlimited plan")
	assert.True(t, mockVPN.createProvision.ExpiryTime.IsZero(), "ExpiryTime must be zero for unlimited plan")
}

func TestSyncService_SyncPendingAdd_KeepsExpiredExpiry(t *testing.T) {
	t.Parallel()

	// The sync layer must NOT move an already-expired expiry by itself: trials
	// must never be extended, and free-client recovery is the xui layer's job
	// (doUpdateClient, guarded by resetDays > 0).
	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	node1 := &database.Node{Name: "sync-expired-node", IsActive: true, Host: "http://se", APIToken: "te", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)

	expired := testutil.PtrTime(time.Now().Add(-time.Hour))

	t.Run("free_plan", func(t *testing.T) {
		plan := &database.Plan{Name: "test-plan-sync-expired-free", DevicesLimit: 1, TrafficLimit: 1024}
		require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)
		require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node1.ID}).Error)

		sub := &database.Subscription{
			TelegramID:     9101,
			Username:       "expiredfree",
			ClientID:       "c-expiredfree",
			SubscriptionID: "s-expiredfree",
			Status:         "active",
			PlanID:         plan.ID,
			ExpiresAt:      expired,
		}
		require.NoError(t, db.CreateSubscription(ctx, sub, ""))
		require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: database.SyncStatusPendingAdd}))

		mockVPN := &mockVPNClient{}
		svc := NewSyncService(db, NodeClients{node1.ID: {Provision: mockVPN}}, []database.Node{*node1})

		require.NoError(t, svc.SyncSubscription(ctx, sub.ID))
		assert.True(t, mockVPN.createCalled)
		assert.True(t, mockVPN.createProvision.ExpiryTime.Equal(*expired), "sync must not extend an expired free client; recovery happens in the xui update layer")
		assert.Equal(t, "monthly", mockVPN.createProvision.TrafficReset)
	})

	t.Run("trial_plan", func(t *testing.T) {
		// The trial plan is seeded by database.NewService; reuse it instead of
		// creating a duplicate (plans.name is unique).
		plan, err := db.GetPlanByName(ctx, database.TrialPlanName)
		require.NoError(t, err)
		require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node1.ID}).Error)

		sub := &database.Subscription{
			TelegramID:     9102,
			Username:       "expiredtrial",
			ClientID:       "c-expiredtrial",
			SubscriptionID: "s-expiredtrial",
			Status:         "active",
			PlanID:         plan.ID,
			ExpiresAt:      expired,
		}
		require.NoError(t, db.CreateSubscription(ctx, sub, ""))
		require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: database.SyncStatusPendingAdd}))

		mockVPN := &mockVPNClient{}
		svc := NewSyncService(db, NodeClients{node1.ID: {Provision: mockVPN}}, []database.Node{*node1})

		require.NoError(t, svc.SyncSubscription(ctx, sub.ID))
		assert.True(t, mockVPN.createCalled)
		assert.True(t, mockVPN.createProvision.ExpiryTime.Equal(*expired), "sync must never extend an expired trial")
		assert.Equal(t, 0, mockVPN.createProvision.ResetDays, "trials must keep reset=0")
	})
}

func TestSyncService_SyncSubscription_PendingRemove(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-sync-rm", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node1 := &database.Node{Name: "sync-rm-node", IsActive: true, Host: "http://sr", APIToken: "tr", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node1.ID}).Error)

	sub := &database.Subscription{
		TelegramID:     6666,
		Username:       "syncrmuser",
		ClientID:       "c-syncrm",
		SubscriptionID: "s-syncrm",
		Status:         "active",
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: database.SyncStatusPendingRemove}))

	mockVPN := &mockVPNClient{}
	clients := NodeClients{node1.ID: {Provision: mockVPN}}
	svc := NewSyncService(db, clients, []database.Node{*node1})

	require.NoError(t, svc.SyncSubscription(ctx, sub.ID))

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	assert.Empty(t, rows, "pending_remove should delete the subscription node record")
	assert.True(t, mockVPN.deleteCalled, "DeleteSubscription should be called on the VPN client")
	assert.Equal(t, sub.ClientID, mockVPN.deleteProvision.ClientID)
	assert.Equal(t, sub.SubscriptionID, mockVPN.deleteProvision.SubID)
}

func TestSyncService_SyncSubscription_UsesFallbackXUIIdentifier(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-sync-fallback", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node1 := &database.Node{Name: "sync-fallback-node", IsActive: true, Host: "http://sf", APIToken: "tf", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node1.ID}).Error)

	sub := &database.Subscription{
		TelegramID:     777000,
		Username:       "",
		ClientID:       "c-syncfallback",
		SubscriptionID: "s-syncfallback",
		Status:         "active",
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: database.SyncStatusPendingAdd}))

	mockVPN := &mockVPNClient{}
	svc := NewSyncService(db, NodeClients{node1.ID: {Provision: mockVPN}}, []database.Node{*node1})

	require.NoError(t, svc.SyncSubscription(ctx, sub.ID))
	assert.Equal(t, "tgId_777000", mockVPN.createProvision.Username)
}

func TestSyncService_SyncPendingNodes_ProcessesOnlyDueNodes(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-sync-due-only", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	nodeDue := &database.Node{Name: "sync-due-node", IsActive: true, Host: "http://sd1", APIToken: "t1", InboundIDs: `[1]`}
	nodeLater := &database.Node{Name: "sync-later-node", IsActive: true, Host: "http://sd2", APIToken: "t2", InboundIDs: `[1]`}

	require.NoError(t, db.GetDB().WithContext(ctx).Create(nodeDue).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(nodeLater).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: nodeDue.ID}).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: nodeLater.ID}).Error)

	sub := &database.Subscription{
		TelegramID:     8888,
		Username:       "dueuser",
		ClientID:       "c-due",
		SubscriptionID: "s-due",
		Status:         "active",
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))

	future := time.Now().UTC().Add(10 * time.Minute)

	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: nodeDue.ID, Status: database.SyncStatusPendingAdd}))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: nodeLater.ID, Status: database.SyncStatusPendingAdd, RetryAt: &future}))

	dueClient := &mockVPNClient{}
	laterClient := &mockVPNClient{}
	svc := NewSyncService(db, NodeClients{nodeDue.ID: {Provision: dueClient}, nodeLater.ID: {Provision: laterClient}}, []database.Node{*nodeDue, *nodeLater})

	require.NoError(t, svc.SyncPendingNodes(ctx))
	assert.True(t, dueClient.createCalled)
	assert.False(t, laterClient.createCalled)

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)

	statusByNode := make(map[uint]database.SubscriptionNode)
	for _, row := range rows {
		statusByNode[row.NodeID] = row
	}

	assert.Equal(t, database.SyncStatusActive, statusByNode[nodeDue.ID].Status)
	assert.Equal(t, database.SyncStatusPendingAdd, statusByNode[nodeLater.ID].Status)
	assert.NotNil(t, statusByNode[nodeLater.ID].RetryAt)
}

// TestSyncService_handleSyncError_NonRetryableParksImmediately checks that an
// error the panel answered with (non-200) parks the node on the first hit:
// retrying cannot succeed, retry_at moves beyond every planning horizon, the
// pending status and the terminal cause stay visible.
func TestSyncService_handleSyncError_NonRetryableParksImmediately(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-sync-park-nonretry", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node1 := &database.Node{Name: "sync-park-nonretry-node", IsActive: true, Host: "http://spnr", APIToken: "tspnr", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node1.ID}).Error)

	sub := &database.Subscription{
		TelegramID:     7778,
		Username:       "syncparknonretry",
		ClientID:       "c-syncparknonretry",
		SubscriptionID: "s-syncparknonretry",
		Status:         "active",
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	sn := &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: database.SyncStatusPendingAdd, RetryCount: 0}
	require.NoError(t, db.CreateSubscriptionNode(ctx, sn))

	svc := NewSyncService(db, nil, []database.Node{*node1})
	svc.handleSyncError(ctx, sn, fmt.Errorf("upstream returned non-200: %w", utils.ErrNon200Response))

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, database.SyncStatusPendingAdd, rows[0].Status, "parking keeps the pending status")
	assert.Equal(t, 0, rows[0].RetryCount, "non-retryable errors must not climb the ladder")
	require.NotNil(t, rows[0].RetryAt)
	assert.True(t, rows[0].RetryAt.After(time.Now().UTC().AddDate(1, 0, 0)), "parked retry_at is beyond every planning horizon")
	require.NotNil(t, rows[0].LastError)
	assert.Contains(t, *rows[0].LastError, utils.ErrNon200Response.Error())

	// The parked record is invisible to both pending scans.
	pending, err := db.GetPendingSync(ctx)
	require.NoError(t, err)
	assert.Empty(t, pending)
}

// TestSyncService_handleSyncError_RetryableClimbsThenParks checks that a
// network timeout retries with backoff, and that once retry_count reaches
// maxSyncRetries the node parks instead of climbing forever.
func TestSyncService_handleSyncError_RetryableClimbsThenParks(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-sync-park-climb", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node1 := &database.Node{Name: "sync-park-climb-node", IsActive: true, Host: "http://spc", APIToken: "tspc", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node1.ID}).Error)

	sub := &database.Subscription{
		TelegramID:     7779,
		Username:       "syncparkclimb",
		ClientID:       "c-syncparkclimb",
		SubscriptionID: "s-syncparkclimb",
		Status:         "active",
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	sn := &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: database.SyncStatusPendingAdd, RetryCount: 0}
	require.NoError(t, db.CreateSubscriptionNode(ctx, sn))

	// A network timeout surfaces as url.Error, which implements net.Error.
	timeoutErr := &url.Error{Op: "Post", URL: "http://panel/api", Err: errors.New("i/o timeout")}
	require.True(t, utils.IsRetryable(timeoutErr), "precondition: url.Error timeout is retryable")

	svc := NewSyncService(db, nil, []database.Node{*node1})

	// Climb the ladder: each hit schedules a near-future retry, increments
	// the counter exactly once and records the timeout text.
	for i := 1; i <= maxSyncRetries; i++ {
		svc.handleSyncError(ctx, sn, timeoutErr)

		rows, err := db.GetBySubscriptionID(ctx, sub.ID)
		require.NoError(t, err)
		require.Len(t, rows, 1)
		require.NotNil(t, rows[0].RetryAt)
		require.True(t, rows[0].RetryAt.Before(time.Now().UTC().Add(2*time.Hour)), "ladder retries stay in the near future")
		assert.Equal(t, i, rows[0].RetryCount, "hit %d must increment the counter to %d", i, i)
		require.NotNil(t, rows[0].LastError, "hit %d must record the error", i)
		assert.Contains(t, *rows[0].LastError, "i/o timeout")
	}

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, maxSyncRetries, rows[0].RetryCount)
	require.NotNil(t, rows[0].RetryAt)
	assert.True(t, rows[0].RetryAt.After(time.Now().UTC()) && rows[0].RetryAt.Before(time.Now().UTC().Add(2*time.Hour)), "ladder retries stay in the near future")

	// Next hit parks.
	svc.handleSyncError(ctx, sn, timeoutErr)

	rows, err = db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, maxSyncRetries, rows[0].RetryCount, "parking does not grow the counter")
	require.NotNil(t, rows[0].RetryAt)
	assert.True(t, rows[0].RetryAt.After(time.Now().UTC().AddDate(1, 0, 0)), "parked retry_at is beyond every planning horizon")

	pending, err := db.GetPendingSync(ctx)
	require.NoError(t, err)
	assert.Empty(t, pending)
}

// TestSyncService_handleSyncError_TransientDBLockRetries checks that SQLite
// write-lock contention — typed SQLITE_BUSY/SQLITE_LOCKED or flattened to
// text — climbs the ladder like a network timeout, that the backed-off record
// stays invisible to the worker until retry_at elapses and is picked up after,
// and that a terminal DB error (constraint violation) parks immediately.
func TestSyncService_handleSyncError_TransientDBLockRetries(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-sync-lock", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node1 := &database.Node{Name: "sync-lock-node", IsActive: true, Host: "http://slk", APIToken: "tslk", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node1.ID}).Error)

	sub := &database.Subscription{
		TelegramID:     7780,
		Username:       "synclockuser",
		ClientID:       "c-synclock",
		SubscriptionID: "s-synclock",
		Status:         "active",
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	sn := &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: database.SyncStatusPendingAdd, RetryCount: 0}
	require.NoError(t, db.CreateSubscriptionNode(ctx, sn))

	svc := NewSyncService(db, nil, []database.Node{*node1})

	steps := []struct {
		name      string
		err       error
		wantInErr string
	}{
		{
			name:      "typed SQLITE_BUSY",
			err:       fmt.Errorf("update subscription node: %w", sqlite3.Error{Code: sqlite3.ErrBusy}),
			wantInErr: "database is locked",
		},
		{
			name:      "flattened lock text",
			err:       errors.New("callback failed: database is locked"),
			wantInErr: "database is locked",
		},
		{
			name:      "typed SQLITE_LOCKED",
			err:       fmt.Errorf("update subscription node: %w", sqlite3.Error{Code: sqlite3.ErrLocked}),
			wantInErr: "database table is locked",
		},
	}

	for i, step := range steps {
		t.Run(step.name, func(t *testing.T) {
			svc.handleSyncError(ctx, sn, step.err)

			rows, err := db.GetBySubscriptionID(ctx, sub.ID)
			require.NoError(t, err)
			require.Len(t, rows, 1)
			assert.Equal(t, i+1, rows[0].RetryCount, "lock contention must climb the ladder")
			require.NotNil(t, rows[0].RetryAt)
			assert.True(t, rows[0].RetryAt.After(time.Now().UTC()), "the ladder schedules a near-future retry")
			require.NotNil(t, rows[0].LastError)
			assert.Contains(t, *rows[0].LastError, step.wantInErr)

			// Backoff is honoured: the worker must not pick the row yet.
			pending, err := db.GetPendingSync(ctx)
			require.NoError(t, err)
			assert.Empty(t, pending, "retry_at in the future hides the row from the scan")
		})
	}

	// Simulate the backoff elapsing: the same ladder record becomes
	// selectable again — exactly what the worker consumes on its next pass.
	past := time.Now().UTC().Add(-time.Minute)
	require.NoError(t, db.UpdateRetry(ctx, sub.ID, node1.ID, sn.RetryCount, &past, sn.LastError))

	pending, err := db.GetPendingSync(ctx)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	assert.Equal(t, node1.ID, pending[0].NodeID)

	// A terminal DB error must park: constraint violations do not fix
	// themselves on retry.
	svc.handleSyncError(ctx, sn, fmt.Errorf("insert: %w", sqlite3.Error{Code: sqlite3.ErrConstraint}))

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, len(steps), rows[0].RetryCount, "parking does not grow the counter")
	require.NotNil(t, rows[0].RetryAt)
	assert.True(t, rows[0].RetryAt.After(time.Now().UTC().AddDate(1, 0, 0)), "parked retry_at is beyond every planning horizon")

	pending, err = db.GetPendingSync(ctx)
	require.NoError(t, err)
	assert.Empty(t, pending)
}

// TestSyncService_handleSyncError_Non200WithLockTextStillParks checks the
// guard: a refused front response quoting "database is locked" in its body is
// still terminal — retrying a refused request cannot succeed.
func TestSyncService_handleSyncError_Non200WithLockTextStillParks(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-sync-non200lock", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node1 := &database.Node{Name: "sync-non200lock-node", IsActive: true, Host: "http://snl", APIToken: "tsnl", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node1.ID}).Error)

	sub := &database.Subscription{
		TelegramID:     7781,
		Username:       "syncnon200lock",
		ClientID:       "c-syncnon200lock",
		SubscriptionID: "s-syncnon200lock",
		Status:         "active",
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	sn := &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: database.SyncStatusPendingAdd, RetryCount: 0}
	require.NoError(t, db.CreateSubscriptionNode(ctx, sn))

	svc := NewSyncService(db, nil, []database.Node{*node1})
	svc.handleSyncError(ctx, sn, fmt.Errorf("%w: database is locked", utils.ErrNon200Response))

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, 0, rows[0].RetryCount, "a non-200 body quoting lock text must not climb the ladder")
	require.NotNil(t, rows[0].RetryAt)
	assert.True(t, rows[0].RetryAt.After(time.Now().UTC().AddDate(1, 0, 0)), "parked retry_at is beyond every planning horizon")

	pending, err := db.GetPendingSync(ctx)
	require.NoError(t, err)
	assert.Empty(t, pending)
}

// TestSyncService_handleSyncError_ContextCancelDoesNotRetry checks R3: a
// caller-ctx cancellation aborts the scan and must not write retry metadata
// for the node.
func TestSyncService_handleSyncError_ContextCancelDoesNotRetry(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-sync-ctx", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node1 := &database.Node{Name: "sync-ctx-node", IsActive: true, Host: "http://scn", APIToken: "tscn", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node1.ID}).Error)

	sub := &database.Subscription{
		TelegramID:     7780,
		Username:       "syncctx",
		ClientID:       "c-syncctx",
		SubscriptionID: "s-syncctx",
		Status:         "active",
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	sn := &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: database.SyncStatusPendingAdd, RetryCount: 0}
	require.NoError(t, db.CreateSubscriptionNode(ctx, sn))

	svc := NewSyncService(db, nil, []database.Node{*node1})
	svc.handleSyncError(ctx, sn, context.Canceled)
	svc.handleSyncError(ctx, sn, context.DeadlineExceeded)

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Zero(t, rows[0].RetryCount, "cancellation must not climb the ladder")
	assert.Nil(t, rows[0].RetryAt)
	assert.Nil(t, rows[0].LastError)
}

func TestCalculateRetryAt(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		retryCount int
		wantMin    time.Duration
		wantMax    time.Duration
	}{
		{"retry 0 -> 1m", 0, 1 * time.Minute, 1*time.Minute + time.Minute},
		{"retry 1 -> 2m", 1, 2 * time.Minute, 2*time.Minute + time.Minute},
		{"retry 2 -> 5m", 2, 5 * time.Minute, 5*time.Minute + time.Minute},
		{"retry 3 -> 15m", 3, 15 * time.Minute, 15*time.Minute + time.Minute},
		{"retry 4 -> 30m", 4, 30 * time.Minute, 30*time.Minute + time.Minute},
		{"retry 5 -> 45m", 5, 45 * time.Minute, 45*time.Minute + time.Minute},
		{"retry 6 -> 60m", 6, 60 * time.Minute, 60*time.Minute + time.Minute},
		{"retry 10 -> 60m", 10, 60 * time.Minute, 60*time.Minute + time.Minute},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := CalculateRetryAt(tt.retryCount)
			diff := got.Sub(time.Now().UTC().Truncate(time.Minute))
			assert.GreaterOrEqual(t, diff, tt.wantMin)
			assert.Less(t, diff, tt.wantMax)
		})
	}
}

func TestSyncService_SyncSubscription_PendingAdd_AlreadyExists(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-sync-add-exists", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node1 := &database.Node{Name: "sync-add-exists-node", IsActive: true, Host: "http://sae", APIToken: "tae", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node1.ID}).Error)

	sub := &database.Subscription{
		TelegramID:     9991,
		Username:       "syncaddexists",
		ClientID:       "c-syncaddexists",
		SubscriptionID: "s-syncaddexists",
		Status:         "active",
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: database.SyncStatusPendingAdd}))

	mockVPN := &mockVPNClient{createError: fmt.Errorf("%w: %w", vpn.ErrSubscriptionAlreadyExists, fmt.Errorf("client already exists"))}
	svc := NewSyncService(db, NodeClients{node1.ID: {Provision: mockVPN}}, []database.Node{*node1})

	require.NoError(t, svc.SyncSubscription(ctx, sub.ID))

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	assert.Len(t, rows, 1)
	assert.Equal(t, database.SyncStatusActive, rows[0].Status, "should mark active when client already exists")
	assert.Equal(t, 0, rows[0].RetryCount, "should not increment retry count")
	assert.True(t, mockVPN.updateCalled, "UpdateSubscription should be called when client already exists")
	assert.Equal(t, XUIEmail(sub.Username, sub.TelegramID), mockVPN.updateProvision.CurrentEmail, "CurrentEmail must identify the existing client on the panel")
	assert.Equal(t, XUIEmail(sub.Username, sub.TelegramID), mockVPN.updateProvision.Username)
	assert.Equal(t, sub.TelegramID, mockVPN.createProvision.TgID, "create must carry the Telegram id")
	assert.Equal(t, sub.TelegramID, mockVPN.updateProvision.TgID, "update must preserve the Telegram id")
}

func TestSyncService_SyncSubscription_PendingAdd_AlreadyExistsUpdateFails(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-sync-add-exists-update-fails", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node1 := &database.Node{Name: "sync-add-exists-update-fails-node", IsActive: true, Host: "http://saeuf", APIToken: "taeuf", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node1.ID}).Error)

	sub := &database.Subscription{
		TelegramID:     9994,
		Username:       "syncaddexistsupdatefails",
		ClientID:       "c-syncaddexistsupdatefails",
		SubscriptionID: "s-syncaddexistsupdatefails",
		Status:         "active",
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: database.SyncStatusPendingAdd}))

	mockVPN := &mockVPNClient{createError: fmt.Errorf("%w: %w", vpn.ErrSubscriptionAlreadyExists, fmt.Errorf("client already exists")), updateError: &url.Error{Op: "Post", URL: "http://panel/api", Err: errors.New("update refused")}}
	svc := NewSyncService(db, NodeClients{node1.ID: {Provision: mockVPN}}, []database.Node{*node1})

	err = svc.SyncSubscription(ctx, sub.ID)
	require.NoError(t, err, "background-style sync: missing VPN client must not propagate")

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	assert.Len(t, rows, 1)
	assert.Equal(t, database.SyncStatusPendingAdd, rows[0].Status)
	assert.Equal(t, 1, rows[0].RetryCount)
	assert.NotNil(t, rows[0].LastError)
	assert.Contains(t, *rows[0].LastError, "update refused")
	assert.True(t, mockVPN.updateCalled)
}

// TestSyncService_SyncSubscription_PendingAdd_UpdateFailsPanelMatchesMarksActive
// — add действительно создал клиента, обязательный update отказал, но панель
// уже несёт целевой конфиг (свежее создание записало whole provision).
// Активация согласуется с выполненной записью на панели, а не оставляет
// orphan-клиента в pending_add.
func TestSyncService_SyncSubscription_PendingAdd_UpdateFailsPanelMatchesMarksActive(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-sync-add-updatefail-match", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node1 := &database.Node{Name: "sync-add-updatefail-match-node", Type: database.NodeType3xUI, IsActive: true, Host: "http://saufm", APIToken: "tsaufm", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node1.ID}).Error)

	expiresAt := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Minute)
	sub := &database.Subscription{
		TelegramID:     9995,
		Username:       "syncaddupdatefailmatch",
		ClientID:       "c-syncaddupdatefailmatch",
		SubscriptionID: "s-syncaddupdatefailmatch",
		Status:         "active",
		PlanID:         plan.ID,
		ExpiresAt:      &expiresAt,
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: database.SyncStatusPendingAdd}))

	email := XUIEmail(sub.Username, sub.TelegramID)
	reader := &testutil.XUIClient{}
	reader.GetClientByEmailFunc = func(context.Context, string) (*xui.ClientRecord, error) {
		record := &xui.ClientRecord{
			Client: xui.ClientConfig{
				Email:           email,
				SubID:           sub.SubscriptionID,
				TotalGB:         plan.TrafficLimit,
				ExpiresAt:       expiresAt.UnixMilli(),
				Enable:          true,
				TgID:            sub.TelegramID,
				Reset:           config.SubscriptionResetDay,
				ResetDay:        0,
				ResetMax:        0,
				TrafficReset:    "monthly",
				TrafficResetDay: 1,
			},
			InboundIDs: []int{1},
		}
		require.NoError(t, json.Unmarshal(fmt.Appendf(nil, `{"id":7,"uuid":%q}`, sub.ClientID), &record.Client))

		return record, nil
	}

	mockVPN := &mockVPNClient{updateError: utils.ErrNon200Response}
	svc := NewSyncService(db, NodeClients{node1.ID: {Provision: mockVPN, Reader: reader}}, []database.Node{*node1})

	require.NoError(t, svc.SyncSubscription(ctx, sub.ID))

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, database.SyncStatusActive, rows[0].Status, "matching panel write must activate the binding")
	assert.Equal(t, 0, rows[0].RetryCount)
	assert.Nil(t, rows[0].RetryAt)
	assert.Nil(t, rows[0].LastError)
	assert.True(t, mockVPN.updateCalled)
	assert.True(t, mockVPN.resetTrafficCalled, "best-effort traffic reset still runs after reconciliation")
}

// TestSyncService_SyncSubscription_PendingAdd_UpdateFailsPanelMismatchParks
// — клиент на панели существует, но не несёт целевой конфиг (silent-no-op
// v3.13 вокруг клиента со старыми лимитами): активировать нельзя, биндинг
// остаётся pending_add и паркуется терминально (retry_count=0), чтобы
// Ping-восстановление ноды не воскрешало детерминированный отказ.
func TestSyncService_SyncSubscription_PendingAdd_UpdateFailsPanelMismatchParks(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-sync-add-updatefail-mismatch", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node1 := &database.Node{Name: "sync-add-updatefail-mismatch-node", Type: database.NodeType3xUI, IsActive: true, Host: "http://saufsm", APIToken: "tsaufsm", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node1.ID}).Error)

	expiresAt := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Minute)
	sub := &database.Subscription{
		TelegramID:     9996,
		Username:       "syncaddupdatefailmismatch",
		ClientID:       "c-syncaddupdatefailmismatch",
		SubscriptionID: "s-syncaddupdatefailmismatch",
		Status:         "active",
		PlanID:         plan.ID,
		ExpiresAt:      &expiresAt,
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: database.SyncStatusPendingAdd}))

	email := XUIEmail(sub.Username, sub.TelegramID)
	reader := &testutil.XUIClient{}
	reader.GetClientByEmailFunc = func(context.Context, string) (*xui.ClientRecord, error) {
		// Клиент существует, но лимит — от старого тарифа: update нужен,
		// активировать свежую привязку нельзя.
		return &xui.ClientRecord{
			Client: xui.ClientConfig{
				Email:           email,
				ID:              sub.ClientID,
				SubID:           sub.SubscriptionID,
				TotalGB:         1 << 20,
				ExpiresAt:       expiresAt.UnixMilli(),
				Enable:          true,
				TgID:            sub.TelegramID,
				Reset:           config.SubscriptionResetDay,
				ResetDay:        0,
				ResetMax:        0,
				TrafficReset:    "monthly",
				TrafficResetDay: 1,
			},
			InboundIDs: []int{1},
		}, nil
	}

	mockVPN := &mockVPNClient{updateError: errors.New("update failed")}
	svc := NewSyncService(db, NodeClients{node1.ID: {Provision: mockVPN, Reader: reader}}, []database.Node{*node1})

	require.NoError(t, svc.SyncSubscription(ctx, sub.ID))

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, database.SyncStatusPendingAdd, rows[0].Status)
	assert.Equal(t, 0, rows[0].RetryCount, "терминальный отказ не растёт в ладдере")
	require.NotNil(t, rows[0].RetryAt)
	assert.True(t, rows[0].RetryAt.After(time.Now().UTC().AddDate(1, 0, 0)), "parked retry_at is beyond every planning horizon")
	require.NotNil(t, rows[0].LastError)
	assert.Contains(t, *rows[0].LastError, "update failed")
}

func TestClientConfigMatchesProvision_LegacyClientID(t *testing.T) {
	t.Parallel()

	provision := vpn.SubscriptionProvision{ClientID: "client-uuid"}
	client := xui.ClientConfig{ID: provision.ClientID, Enable: true}

	assert.True(t, clientConfigMatchesProvision(client, provision), "legacy string id identifies the client when uuid is absent")
	client.UUID = "different-uuid"
	assert.False(t, clientConfigMatchesProvision(client, provision), "a mismatched uuid must not be masked by id")
}

func TestSyncService_SyncSubscription_PendingAdd_UpdateRefusedAndPanelReadFailsRetries(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)
	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-sync-add-verify-retry", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)
	node := &database.Node{Name: "sync-add-verify-retry-node", Type: database.NodeType3xUI, IsActive: true, InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node.ID}).Error)

	sub := &database.Subscription{
		TelegramID:     9997,
		Username:       "syncaddverifyretry",
		ClientID:       "c-syncaddverifyretry",
		SubscriptionID: "s-syncaddverifyretry",
		Status:         "active",
		PlanID:         plan.ID,
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node.ID, Status: database.SyncStatusPendingAdd}))

	readErr := &net.OpError{Op: "read", Err: errors.New("connection reset")}
	reader := &testutil.XUIClient{GetClientByEmailFunc: func(context.Context, string) (*xui.ClientRecord, error) {
		return nil, readErr
	}}
	mockVPN := &mockVPNClient{updateError: utils.ErrNon200Response}
	svc := NewSyncService(db, NodeClients{node.ID: {Provision: mockVPN, Reader: reader}}, []database.Node{*node})

	require.NoError(t, svc.SyncSubscription(ctx, sub.ID))

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, database.SyncStatusPendingAdd, rows[0].Status)
	assert.Equal(t, 1, rows[0].RetryCount)
	require.NotNil(t, rows[0].RetryAt)
	assert.True(t, rows[0].RetryAt.Before(time.Now().Add(time.Hour)))
	require.NotNil(t, rows[0].LastError)
	assert.Contains(t, *rows[0].LastError, utils.ErrNon200Response.Error())
	assert.Contains(t, *rows[0].LastError, readErr.Error())
}

func TestSyncService_SyncSubscription_PendingRemove_NotFound(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-sync-rm-notfound", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node1 := &database.Node{Name: "sync-rm-notfound-node", IsActive: true, Host: "http://srnf", APIToken: "trnf", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node1.ID}).Error)

	sub := &database.Subscription{
		TelegramID:     9992,
		Username:       "syncrmnotfound",
		ClientID:       "c-syncrmnotfound",
		SubscriptionID: "s-syncrmnotfound",
		Status:         "active",
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: database.SyncStatusPendingRemove}))

	mockVPN := &mockVPNClient{deleteError: fmt.Errorf("%w: %w", vpn.ErrSubscriptionNotFound, fmt.Errorf("client not found"))}
	svc := NewSyncService(db, NodeClients{node1.ID: {Provision: mockVPN}}, []database.Node{*node1})

	require.NoError(t, svc.SyncSubscription(ctx, sub.ID))

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	assert.Empty(t, rows, "should delete subscription node when client not found")
}

func TestSyncService_SyncSubscription_PendingAdd_RetryOnOtherError(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-sync-add-retry", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node1 := &database.Node{Name: "sync-add-retry-node", IsActive: true, Host: "http://sar", APIToken: "tar", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node1.ID}).Error)

	sub := &database.Subscription{
		TelegramID:     9993,
		Username:       "syncaddretry",
		ClientID:       "c-syncaddretry",
		SubscriptionID: "s-syncaddretry",
		Status:         "active",
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: database.SyncStatusPendingAdd}))

	// net.OpError("connection refused") is retryable by the policy, so the
	// item ladders: RetryCount 1 and a near-future retry_at.
	mockVPN := &mockVPNClient{createError: &net.OpError{Op: "dial", Err: errors.New("connection refused")}}
	svc := NewSyncService(db, NodeClients{node1.ID: {Provision: mockVPN}}, []database.Node{*node1})

	err = svc.SyncSubscription(ctx, sub.ID)
	require.NoError(t, err, "background-style sync: per-node failure must not propagate")

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	assert.Len(t, rows, 1)
	assert.Equal(t, database.SyncStatusPendingAdd, rows[0].Status)
	assert.Equal(t, 1, rows[0].RetryCount)
}

// TestSyncService_SyncSubscription_NoVPNClientKeepsPending checks that a
// missing VPN client (node in the snapshot but no client registered) keeps the
// binding in its current pending status with a retry scheduled — for every
// pending status alike.
func TestSyncService_SyncSubscription_NoVPNClientKeepsPending(t *testing.T) {
	t.Parallel()

	for _, status := range []database.SyncStatus{database.SyncStatusPendingAdd, database.SyncStatusPendingUpdate, database.SyncStatusPendingRemove} {
		t.Run(string(status), func(t *testing.T) {
			t.Parallel()

			db, err := testutil.NewTestDatabaseService(t)
			require.NoError(t, err)

			ctx := context.Background()

			plan := &database.Plan{Name: "test-plan-sync-no-vpn-client-" + string(status), DevicesLimit: 1, TrafficLimit: 1024}
			require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

			node1 := &database.Node{Name: "sync-no-vpn-client-node-" + string(status), IsActive: true, Host: "http://snvc", APIToken: "tsnvc", InboundIDs: `[1]`}
			require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)
			require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node1.ID}).Error)

			sub := &database.Subscription{
				TelegramID:     9995,
				Username:       "syncnovpnclient",
				ClientID:       "c-syncnovpnclient",
				SubscriptionID: "s-syncnovpnclient",
				Status:         "active",
				PlanID:         plan.ID,
				ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
			}
			require.NoError(t, db.CreateSubscription(ctx, sub, ""))
			require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: status}))

			svc := NewSyncService(db, NodeClients{}, []database.Node{*node1})

			err = svc.SyncSubscription(ctx, sub.ID)
			require.NoError(t, err, "background-style sync: missing VPN client must not propagate")

			rows, err := db.GetBySubscriptionID(ctx, sub.ID)
			require.NoError(t, err)
			assert.Len(t, rows, 1)
			assert.Equal(t, status, rows[0].Status, "missing VPN client must keep the binding in its pending status")
			assert.Equal(t, 1, rows[0].RetryCount)
			assert.NotNil(t, rows[0].LastError)
		})
	}
}

func TestSyncService_SyncSubscription_PendingUpdate_ResetTrafficBestEffort(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-sync-update-reset-fail", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node1 := &database.Node{Name: "sync-update-reset-fail-node", IsActive: true, Host: "http://surf", APIToken: "turf", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node1.ID}).Error)

	sub := &database.Subscription{
		TelegramID:     9999,
		Username:       "syncupdateresetfail",
		ClientID:       "c-syncupdateresetfail",
		SubscriptionID: "s-syncupdateresetfail",
		Status:         "active",
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: database.SyncStatusPendingUpdate}))

	mock := &mockVPNClient{resetTrafficError: errors.New("panel reset failed")}
	svc := NewSyncService(db, NodeClients{node1.ID: {Provision: mock}}, []database.Node{*node1})

	err = svc.SyncSubscription(ctx, sub.ID)
	require.NoError(t, err, "reset traffic failure is best-effort and must not fail the sync")

	assert.True(t, mock.resetTrafficCalled)

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, database.SyncStatusActive, rows[0].Status, "node must still be marked active despite reset failure")
}

// Запрошенная ревью проверка: сброс успешен → запись active неуспешна →
// появляется новый расход → повторная попытка не стирает его.
func TestSyncService_PendingAdd_ResetTrafficIsOneTimeAcrossRetries(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-sync-add-reset-once", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node1 := &database.Node{Name: "sync-add-reset-once-node", IsActive: true, Host: "http://saro", APIToken: "taro", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node1.ID}).Error)

	sub := &database.Subscription{
		TelegramID:     9997,
		Username:       "syncaddresetonce",
		ClientID:       "c-syncaddresetonce",
		SubscriptionID: "s-syncaddresetonce",
		Status:         "active",
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: database.SyncStatusPendingAdd}))

	store := &failActiveMarkStore{SyncStore: db, failNextActiveWrite: true}
	client := &mockVPNClient{}
	svc := NewSyncService(store, NodeClients{node1.ID: {Provision: client}}, []database.Node{*node1})

	// Pass 1: create+update and the one-time reset succeed, the mark-active
	// write fails — the binding stays pending_add with traffic_reset_done=1.
	require.NoError(t, svc.SyncSubscription(ctx, sub.ID))
	require.Equal(t, 1, client.resetTrafficCalls, "first pass must perform the one-time reset")

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, database.SyncStatusPendingAdd, rows[0].Status)
	assert.True(t, rows[0].TrafficResetDone, "successful reset must be persisted across the failed active write")

	// Between passes the user accrues new usage. Pass 2 must only re-deliver
	// settings and mark active — it must NOT reset the counter again.
	store.failNextActiveWrite = false
	require.NoError(t, svc.SyncSubscription(ctx, sub.ID))
	require.Equal(t, 1, client.resetTrafficCalls, "retry after a failed active write must not reset again and wipe new usage")

	rows, err = db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, database.SyncStatusActive, rows[0].Status)
}

// Регрессия: если сброс трафика съедает весь бюджет контекста синка (на
// платёжном пути paymentSyncTimeout=20s при долгих ретраях панели), старая
// реализация передавала в запись статуса уже истёкший ctx — GORM не выполнял
// запрос, привязка застревала в pending_add, а ошибка не проходила через
// handleSyncError (retry_count не рос, восстановление — только следующим
// проходом воркера). Фикс ограничивает сброс собственным бюджетом
// (resetBudget), оставляя родительскому ctx запас на authoritative-запись active.
func TestSyncService_PendingAdd_ResetTrafficBudgeted_MarkActiveStillSucceeds(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	parentCtx, parentCancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer parentCancel()

	ctx := parentCtx

	plan := &database.Plan{Name: "test-plan-sync-add-reset-budget", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node1 := &database.Node{Name: "sync-add-reset-budget-node", IsActive: true, Host: "http://sarb", APIToken: "tarb", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node1.ID}).Error)

	sub := &database.Subscription{
		TelegramID:     9995,
		Username:       "syncaddresetbudget",
		ClientID:       "c-syncaddresetbudget",
		SubscriptionID: "s-syncaddresetbudget",
		Status:         "active",
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: database.SyncStatusPendingAdd}))

	// Reset блокируется до истечения своего ctx: без фикса это был бы весь
	// родительский бюджет (500ms), и запись active упала бы на истёкшем ctx.
	// С фиксом сброс ограничен resetBudget (200ms) — родителю остаётся запас.
	mock := &mockVPNClient{resetTrafficBlock: true}
	svc := NewSyncService(db, NodeClients{node1.ID: {Provision: mock}}, []database.Node{*node1})
	svc.resetBudget = 200 * time.Millisecond

	require.NoError(t, svc.SyncSubscription(ctx, sub.ID),
		"сброс без ограничения исчерпал бы бюджет родителя; запись active обязана пройти")

	assert.True(t, mock.resetTrafficCalled, "reset должен быть вызван и ограничен своим бюджетом")

	rows, err := db.GetBySubscriptionID(context.Background(), sub.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, database.SyncStatusActive, rows[0].Status, "mark active должен выполниться на живом родительском ctx")
}

// Фактическая смена тарифа снова требует сброс: traffic_reset_done из
// предыдущего цикла не отменяет ResetTraffic при новом pending_update.
func TestSyncService_PendingUpdate_ResetReArmsOnPlanChange(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-sync-update-rearm", DevicesLimit: 1, TrafficLimit: 2048}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node1 := &database.Node{Name: "sync-update-rearm-node", IsActive: true, Host: "http://suru", APIToken: "turu", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node1.ID}).Error)

	sub := &database.Subscription{
		TelegramID:     9998,
		Username:       "syncupdaterearm",
		ClientID:       "c-syncupdaterearm",
		SubscriptionID: "s-syncupdaterearm",
		Status:         "active",
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	// A binding from a previous cycle that already consumed its reset.
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{
		SubscriptionID:   sub.ID,
		NodeID:           node1.ID,
		Status:           database.SyncStatusActive,
		TrafficResetDone: true,
	}))

	client := &mockVPNClient{}
	svc := NewSyncService(db, NodeClients{node1.ID: {Provision: client}}, []database.Node{*node1})

	// First plan change: active→pending_update re-arms the reset.
	require.NoError(t, svc.ApplyPlanToSubscription(ctx, sub.ID))
	require.NoError(t, svc.SyncSubscription(ctx, sub.ID))
	require.Equal(t, 1, client.resetTrafficCalls, "an actual plan change must reset even after a previous cycle already reset")

	// Second plan change after the cycle completed: reset runs again.
	require.NoError(t, svc.ApplyPlanToSubscription(ctx, sub.ID))
	require.NoError(t, svc.SyncSubscription(ctx, sub.ID))
	require.Equal(t, 2, client.resetTrafficCalls, "every actual plan change resets the counter once")
}

func TestSyncService_SyncSubscription_PendingRemove_InactiveNodeDropsBinding(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-sync-rm-inactive", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node1 := &database.Node{Name: "sync-rm-inactive-node", Host: "http://srni", APIToken: "trni", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)
	// GORM's default:true tag omits the zero-valued bool on Create, so flip the
	// column explicitly to produce a genuinely inactive node.
	require.NoError(t, db.GetDB().WithContext(ctx).Model(&database.Node{}).Where("id = ?", node1.ID).Update("is_active", false).Error)

	sub := &database.Subscription{
		TelegramID:     9998,
		Username:       "syncrminactive",
		ClientID:       "c-syncrminactive",
		SubscriptionID: "s-syncrminactive",
		Status:         "active",
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: database.SyncStatusPendingRemove}))

	// Inactive nodes are not loaded into the runtime snapshot, so there is no
	// VPN client — the stale binding must be dropped, not retried forever.
	svc := NewSyncService(db, NodeClients{}, nil)

	require.NoError(t, svc.SyncSubscription(ctx, sub.ID))

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	assert.Empty(t, rows, "pending_remove on an inactive node must drop the stale binding")
}

// An inactive node is out of provisioning, but its server may still serve the
// already-provisioned VPN clients. Revoke must delete the client through the
// removal-only registry BEFORE dropping the binding: otherwise /sub answers 404
// while the imported profile keeps connecting.
func TestSyncService_SyncSubscription_PendingRemove_InactiveNodeRemovesClient(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-sync-rm-live", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node1 := &database.Node{Name: "sync-rm-live-node", Host: "http://srl", APIToken: "trl", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Model(&database.Node{}).Where("id = ?", node1.ID).Update("is_active", false).Error)

	sub := &database.Subscription{
		TelegramID:     9999,
		Username:       "syncrmlive",
		ClientID:       "c-syncrmlive",
		SubscriptionID: "s-syncrmlive",
		Status:         "active",
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: database.SyncStatusPendingRemove}))

	removal := &mockVPNClient{}
	svc := NewSyncService(db, NodeClients{}, []database.Node{*node1})
	svc.SetRemovalClients(RemovalClients{node1.ID: removal})

	require.NoError(t, svc.SyncSubscription(ctx, sub.ID))

	assert.True(t, removal.deleteCalled, "inactive node must still have its VPN client removed")
	assert.Equal(t, "s-syncrmlive", removal.deleteProvision.SubID, "removal must carry the subscription id of the deprovisioned binding")

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	assert.Empty(t, rows, "binding must be closed after the external removal")
}

// A removal client whose panel refuses the delete (or is unreachable) must not
// park the pending_remove row: the binding is dropped anyway — best-effort
// removal cannot leave an endless retry the operator cannot resolve.
func TestSyncService_SyncSubscription_PendingRemove_InactiveNodeRemovalFailureStillDropsBinding(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-sync-rm-fail", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node1 := &database.Node{Name: "sync-rm-fail-node", Host: "http://srf", APIToken: "trf", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Model(&database.Node{}).Where("id = ?", node1.ID).Update("is_active", false).Error)

	sub := &database.Subscription{
		TelegramID:     9997,
		Username:       "syncrmfail",
		ClientID:       "c-syncrmfail",
		SubscriptionID: "s-syncrmfail",
		Status:         "active",
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: database.SyncStatusPendingRemove}))

	removal := &mockVPNClient{deleteError: errors.New("panel unreachable")}
	svc := NewSyncService(db, NodeClients{}, []database.Node{*node1})
	svc.SetRemovalClients(RemovalClients{node1.ID: removal})

	require.NoError(t, svc.SyncSubscription(ctx, sub.ID), "best-effort removal failure must not fail the sync")

	assert.True(t, removal.deleteCalled)

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	assert.Empty(t, rows, "binding must be dropped even when the external removal failed")
}

// The former TestSyncService_SyncSubscription_PendingRemove_MissingNodeDropsBinding
// was removed: with SQLite foreign-key enforcement enabled (DSN _foreign_keys=on)
// and the ON DELETE CASCADE on subscription_nodes.node_id (migration 022), a
// binding referencing a nonexistent node cannot be inserted in the first place.
// The drop-binding path is still covered by
// TestSyncService_SyncSubscription_PendingRemove_InactiveNodeDropsBinding and the
// retry path by TestSyncService_SyncSubscription_PendingRemove_NoVPNClientKeepsPending.

// A revoked subscription must never have its plan bindings rebuilt: reconcile
// is the last step of SyncPendingNodes, so recreating pending_add rows there
// would make the next worker tick re-provision VPN clients and silently restore
// access for a user whose subscription was revoked (e.g. admin /del or
// broadcast deactivation beyond the immediate-sync budget). This exercises the
// full worker path, not just reconcile in isolation — the pending_remove row
// still deprovisions while reconcile must not re-add plan nodes.
func TestSyncService_SyncPendingNodes_RevokedSubscriptionNotReprovisioned(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-sync-revoked", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node1 := &database.Node{Name: "sync-revoked-node", Type: database.NodeType3xUI, IsActive: true, Host: "http://srev", APIToken: "trev", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node1).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node1.ID}).Error)

	sub := &database.Subscription{
		TelegramID:     9991,
		Username:       "syncrevoked",
		ClientID:       "c-syncrevoked",
		SubscriptionID: "s-syncrevoked",
		Status:         string(database.SubscriptionStatusRevoked),
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node1.ID, Status: database.SyncStatusPendingRemove}))

	mockVPN := &mockVPNClient{}
	svc := NewSyncService(db, NodeClients{node1.ID: {Provision: mockVPN}}, []database.Node{*node1})

	require.NoError(t, svc.SyncPendingNodes(ctx))

	assert.True(t, mockVPN.deleteCalled, "pending_remove must still deprovision the revoked subscription")
	assert.False(t, mockVPN.createCalled, "a revoked subscription must never be re-provisioned on a node")

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	assert.Empty(t, rows, "reconcile must not recreate pending_add bindings for a revoked subscription")

	// Control: an expired subscription is NOT covered by the guard — reconcile
	// runs for it, so the same pending_remove + in-plan node is re-queued as
	// pending_add on the next worker pass.
	expiredSub := &database.Subscription{
		TelegramID:     9990,
		Username:       "syncexpiredcontrol",
		ClientID:       "c-syncexpiredcontrol",
		SubscriptionID: "s-syncexpiredcontrol",
		Status:         string(database.SubscriptionStatusExpired),
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(-24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, expiredSub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: expiredSub.ID, NodeID: node1.ID, Status: database.SyncStatusPendingRemove}))

	expiredMock := &mockVPNClient{}
	svc = NewSyncService(db, NodeClients{node1.ID: {Provision: expiredMock}}, []database.Node{*node1})
	require.NoError(t, svc.SyncPendingNodes(ctx))

	expiredRows, err := db.GetBySubscriptionID(ctx, expiredSub.ID)
	require.NoError(t, err)
	require.Len(t, expiredRows, 1, "reconcile must run for a non-revoked subscription")
	assert.Equal(t, database.SyncStatusPendingAdd, expiredRows[0].Status, "expired subscription is re-queued, unlike a revoked one")
}

func TestSyncService_SyncPendingNodes_ContinuesAfterNodeFailure(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	planOne := &database.Plan{Name: "test-plan-sync-continue-one", DevicesLimit: 1, TrafficLimit: 1024}
	planTwo := &database.Plan{Name: "test-plan-sync-continue-two", DevicesLimit: 1, TrafficLimit: 1024}

	require.NoError(t, db.GetDB().WithContext(ctx).Create(planOne).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(planTwo).Error)

	nodeOne := &database.Node{Name: "sync-continue-one", Type: database.NodeType3xUI, IsActive: true, Host: "http://one", APIToken: "one", InboundIDs: `[1]`}
	nodeTwo := &database.Node{Name: "sync-continue-two", Type: database.NodeType3xUI, IsActive: true, Host: "http://two", APIToken: "two", InboundIDs: `[1]`}

	require.NoError(t, db.GetDB().WithContext(ctx).Create(nodeOne).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(nodeTwo).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: planOne.ID, NodeID: nodeOne.ID}).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: planTwo.ID, NodeID: nodeTwo.ID}).Error)

	subOne := &database.Subscription{TelegramID: 9101, Username: "sync-continue-one", ClientID: "client-one", SubscriptionID: "sub-one", Status: "active", PlanID: planOne.ID, ExpiresAt: testutil.PtrTime(time.Now().Add(24 * time.Hour))}
	subTwo := &database.Subscription{TelegramID: 9102, Username: "sync-continue-two", ClientID: "client-two", SubscriptionID: "sub-two", Status: "active", PlanID: planTwo.ID, ExpiresAt: testutil.PtrTime(time.Now().Add(24 * time.Hour))}

	require.NoError(t, db.CreateSubscription(ctx, subOne, ""))
	require.NoError(t, db.CreateSubscription(ctx, subTwo, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: subOne.ID, NodeID: nodeOne.ID, Status: database.SyncStatusPendingAdd}))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: subTwo.ID, NodeID: nodeTwo.ID, Status: database.SyncStatusPendingAdd}))

	// A retryable network failure on node one: the item ladders and the run
	// is still reported as degraded via the aggregate error.
	failedClient := &mockVPNClient{createError: &net.OpError{Op: "dial", Err: errors.New("node one unavailable")}}
	successClient := &mockVPNClient{}
	svc := NewSyncService(db, NodeClients{nodeOne.ID: {Provision: failedClient}, nodeTwo.ID: {Provision: successClient}}, []database.Node{*nodeOne, *nodeTwo})

	err = svc.SyncPendingNodes(ctx)
	require.Error(t, err, "a per-node failure must surface as an aggregate error so the caller can observe degraded runs")
	assert.ErrorIs(t, err, failedClient.createError, "the aggregate error must contain the nodeOne failure via errors.Join")

	rowsOne, err := db.GetBySubscriptionID(ctx, subOne.ID)
	require.NoError(t, err)
	require.Len(t, rowsOne, 1)
	assert.Equal(t, database.SyncStatusPendingAdd, rowsOne[0].Status)
	assert.Equal(t, 1, rowsOne[0].RetryCount)
	require.NotNil(t, rowsOne[0].LastError)
	assert.Contains(t, *rowsOne[0].LastError, "node one unavailable")

	rowsTwo, err := db.GetBySubscriptionID(ctx, subTwo.ID)
	require.NoError(t, err)
	require.Len(t, rowsTwo, 1)
	assert.Equal(t, database.SyncStatusActive, rowsTwo[0].Status)
	assert.Equal(t, 0, rowsTwo[0].RetryCount)
	assert.True(t, failedClient.createCalled)
	assert.True(t, successClient.createCalled)
}

func TestSyncService_SyncNodes_ReferrerErrorRetriesAndContinues(t *testing.T) {
	t.Parallel()

	referrerErr := errors.New("referrer lookup failed")
	retryNodes := make([]uint, 0, 2)
	db := testutil.NewServiceStoreFake()
	db.GetPlanByIDFunc = func(context.Context, uint) (*database.Plan, error) {
		return &database.Plan{ID: 7, Name: database.FreePlanName, TrafficLimit: 1024}, nil
	}
	db.GetInviteByCodeFunc = func(context.Context, string) (*database.Invite, error) {
		return nil, referrerErr
	}
	db.UpdateRetryFunc = func(_ context.Context, _, nodeID uint, _ int, _ *time.Time, _ *string) error {
		retryNodes = append(retryNodes, nodeID)
		return nil
	}

	clients := NodeClients{1: {Provision: &mockVPNClient{}}, 2: {Provision: &mockVPNClient{}}}
	svc := NewSyncService(db, clients, []database.Node{
		{ID: 1, Type: database.NodeType3xUI, IsActive: true},
		{ID: 2, Type: database.NodeType3xUI, IsActive: true},
	})
	sub := &database.Subscription{
		ID:             42,
		PlanID:         7,
		TelegramID:     100,
		Username:       "sync-user",
		ClientID:       "client-42",
		SubscriptionID: "sub-42",
		InviteCode:     testutil.PtrString("REFER123"),
	}
	pending := []database.SubscriptionNode{
		{SubscriptionID: 42, NodeID: 1, Status: database.SyncStatusPendingAdd},
		{SubscriptionID: 42, NodeID: 2, Status: database.SyncStatusPendingAdd},
	}

	err := svc.syncNodes(context.Background(), sub, pending)
	require.Error(t, err)
	assert.ErrorIs(t, err, referrerErr)
	assert.ElementsMatch(t, []uint{1, 2}, retryNodes)
	assert.False(t, clients[1].Provision.(*mockVPNClient).createCalled)
	assert.False(t, clients[2].Provision.(*mockVPNClient).createCalled)
}

func TestSyncService_SyncPendingNodes_JoinsErrors(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	loadErr := errors.New("load subscription failed")
	reconcileErr := errors.New("load plan nodes failed")
	sub := &database.Subscription{ID: 10, TelegramID: 9998, Username: "syncjoinerrors", PlanID: 1}
	pending := []database.SubscriptionNode{
		{SubscriptionID: 10, NodeID: 1, Status: database.SyncStatusPendingAdd},
		{SubscriptionID: 20, NodeID: 2, Status: database.SyncStatusPendingAdd},
	}

	db := testutil.NewServiceStoreFake()
	db.GetPendingSyncFunc = func(ctx context.Context) ([]database.SubscriptionNode, error) {
		return pending, nil
	}
	db.GetByIDFunc = func(ctx context.Context, id uint) (*database.Subscription, error) {
		switch id {
		case 10:
			return sub, nil
		case 20:
			return nil, loadErr
		default:
			return nil, errors.New("unexpected subscription")
		}
	}
	db.GetNodesByPlanIDFunc = func(ctx context.Context, planID uint) ([]database.Node, error) {
		return nil, reconcileErr
	}
	db.GetPendingBySubscriptionIDFunc = func(ctx context.Context, subscriptionID uint) ([]database.SubscriptionNode, error) {
		if subscriptionID == 10 {
			return []database.SubscriptionNode{
				{SubscriptionID: 10, NodeID: 1, Status: database.SyncStatusPendingAdd},
			}, nil
		}

		return []database.SubscriptionNode{}, nil
	}
	db.GetBySubscriptionIDFunc = func(ctx context.Context, subscriptionID uint) ([]database.SubscriptionNode, error) {
		return []database.SubscriptionNode{}, nil
	}

	svc := NewSyncService(db, NodeClients{}, nil)

	err := svc.SyncPendingNodes(ctx)
	require.Error(t, err)
	assert.ErrorIs(t, err, loadErr)
	assert.ErrorIs(t, err, reconcileErr)
}

func TestSyncService_lockSubscription_Timeout(t *testing.T) {
	t.Parallel()

	db := testutil.NewServiceStoreFake()
	svc := newTestSyncService(t, db, nil)
	// Pin the production timeout so the elapsed-time assertion is stable.
	svc.lockTimeout = 2 * time.Minute

	// Holder grabs the lock and keeps it indefinitely.
	holdCtx := context.Background()
	release, err := svc.lockSubscription(holdCtx, 42)
	require.NoError(t, err)

	defer release()

	// A waiter must not block forever when the holder hangs.
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	start := time.Now()
	_, err = svc.lockSubscription(ctx, 42)
	elapsed := time.Since(start)

	require.Error(t, err)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, elapsed, svc.lockTimeout,
		"waiter must not wait the full subscriptionLockTimeout when ctx is short")
}

func TestSyncService_lockSubscription_TimeoutWhenAlreadyHeld(t *testing.T) {
	t.Parallel()

	db := testutil.NewServiceStoreFake()
	svc := newTestSyncService(t, db, nil)
	// Override the production two-minute timeout so the already-held case is
	// bounded to a short duration in this test.
	svc.lockTimeout = 30 * time.Millisecond

	// Take the lock and never release it.
	holdCtx := context.Background()
	release, err := svc.lockSubscription(holdCtx, 7)
	require.NoError(t, err)
	// NB: intentionally do not call release() — simulate a stuck holder.
	_ = release

	// Without an outer deadline, the acquisition is bounded by the internal
	// subscriptionLockTimeout so other goroutines can't block forever.
	start := time.Now()
	_, err = svc.lockSubscription(context.Background(), 7)
	elapsed := time.Since(start)

	require.Error(t, err)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.GreaterOrEqual(t, elapsed, svc.lockTimeout,
		"waiter should wait up to subscriptionLockTimeout when ctx has no deadline")
	assert.Less(t, elapsed, svc.lockTimeout+30*time.Second,
		"waiter must not wait unbounded")
}

// TestSyncService_buildNodeProvision covers the single provision assembly:
// the target plan's product settings are written explicitly, independent of
// whatever profile the panel had from a previous plan.
func TestSyncService_buildNodeProvision(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	expiresAt := time.Now().UTC().Add(48 * time.Hour).Truncate(time.Minute)

	paidPlan := &database.Plan{Name: "prov-build-paid", DevicesLimit: 1, TrafficLimit: 4096}
	trialPlan := &database.Plan{Name: database.TrialPlanName, DevicesLimit: 1, TrafficLimit: 1024}
	unlimitedPlan := &database.Plan{Name: "prov-build-unlimited", DevicesLimit: 1, TrafficLimit: 0}
	freePlan := &database.Plan{Name: database.FreePlanName, DevicesLimit: 1, TrafficLimit: 20 << 30}

	tests := []struct {
		name     string
		plan     *database.Plan
		noExpiry bool
		check    func(t *testing.T, provision vpn.SubscriptionProvision)
	}{
		{
			name: "paid_limited_writes_default_profile",
			plan: paidPlan,
			check: func(t *testing.T, provision vpn.SubscriptionProvision) {
				assert.Equal(t, config.SubscriptionResetDay, provision.ResetDays)
				assert.Equal(t, 0, provision.ResetDay)
				assert.Equal(t, 1, provision.TrafficResetDay)
				assert.Equal(t, 0, provision.ResetMax)
				assert.Equal(t, "monthly", provision.TrafficReset)
			},
		},
		{
			name: "trial_writes_never_profile",
			plan: trialPlan,
			check: func(t *testing.T, provision vpn.SubscriptionProvision) {
				assert.Equal(t, 0, provision.ResetDays, "trial must not auto-renew")
				assert.Equal(t, "never", provision.TrafficReset, "trial quota must not renew")
				assert.Equal(t, 0, provision.ResetMax)
			},
		},
		{
			name: "unlimited_plan_gets_no_profile_and_no_expiry",
			plan: unlimitedPlan,
			check: func(t *testing.T, provision vpn.SubscriptionProvision) {
				assert.Zero(t, provision.ResetDays)
				assert.Empty(t, provision.TrafficReset)
				assert.True(t, provision.ExpiryTime.IsZero())
			},
		},
		{
			// Regression: canonical free must always get the product default
			// profile and a fresh 30-day expiry anchor when ExpiresAt is nil.
			name:     "free_plan_writes_default_profile_and_expiry_anchor",
			plan:     freePlan,
			noExpiry: true,
			check: func(t *testing.T, provision vpn.SubscriptionProvision) {
				assert.Equal(t, config.SubscriptionResetDay, provision.ResetDays)
				assert.Equal(t, 0, provision.ResetMax)
				assert.Equal(t, "monthly", provision.TrafficReset)
				assert.Equal(t, 1, provision.TrafficResetDay)
				assert.Equal(t, int64(20<<30), provision.TrafficBytes)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			db := testutil.NewServiceStoreFake()
			db.GetPlanByIDFunc = func(_ context.Context, _ uint) (*database.Plan, error) {
				return tt.plan, nil
			}

			sub := &database.Subscription{
				TelegramID:     4242,
				Username:       "provuser",
				ClientID:       "c-prov",
				SubscriptionID: "s-prov",
				Status:         "active",
				PlanID:         tt.plan.ID,
			}
			if !tt.noExpiry {
				sub.ExpiresAt = testutil.PtrTime(expiresAt)
			}

			svc := NewSyncService(db, NodeClients{}, nil)

			provision, err := svc.buildNodeProvision(ctx, sub)
			require.NoError(t, err)

			assert.Equal(t, sub.ClientID, provision.ClientID)
			assert.Equal(t, sub.Username, provision.Username)
			assert.Equal(t, sub.SubscriptionID, provision.SubID)
			assert.Equal(t, tt.plan.TrafficLimit, provision.TrafficBytes)
			assert.Equal(t, sub.TelegramID, provision.TgID)
			switch {
			case tt.noExpiry:
				want := time.Now().UTC().Truncate(time.Minute).AddDate(0, 0, config.SubscriptionResetDay)
				assert.WithinDuration(t, want, provision.ExpiryTime, 2*time.Minute,
					"free downgrade must get a fresh renewal anchor")
			case tt.plan.TrafficLimit > 0:
				assert.Equal(t, expiresAt, provision.ExpiryTime, "existing expiry must be carried as-is")
			}

			tt.check(t, provision)
		})
	}
}

// TestSyncService_buildNodeProvision_DefaultExpiryWhenNone checks the fallback
// expiry for a subscription without ExpiresAt: now (minute-truncated) plus
// config.SubscriptionResetDay.
func TestSyncService_buildNodeProvision_DefaultExpiryWhenNone(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	db := testutil.NewServiceStoreFake()

	plan := &database.Plan{Name: "prov-default-expiry", DevicesLimit: 1, TrafficLimit: 1024}
	db.GetPlanByIDFunc = func(_ context.Context, _ uint) (*database.Plan, error) {
		return plan, nil
	}

	sub := &database.Subscription{
		TelegramID:     4244,
		Username:       "noexpiry",
		ClientID:       "c-noexpiry",
		SubscriptionID: "s-noexpiry",
		Status:         "active",
		PlanID:         plan.ID,
	}

	svc := NewSyncService(db, NodeClients{1: {}}, nil)

	provision, err := svc.buildNodeProvision(ctx, sub)
	require.NoError(t, err)

	want := time.Now().UTC().Truncate(time.Minute).AddDate(0, 0, config.SubscriptionResetDay)
	assert.True(t, provision.ExpiryTime.Equal(want),
		"fallback expiry must be minute-truncated now plus SubscriptionResetDay")
}

// TestSyncService_SyncSubscription_PendingUpdate_AppliesPlanSettingsOverPanelProfile
// runs the full update path end-to-end: a plan change writes the target plan's
// product profile (monthly reset on day 1, reset=30, unlimited renewals),
// regardless of any profile left on the panel by the previous plan.
func TestSyncService_SyncSubscription_PendingUpdate_AppliesPlanSettingsOverPanelProfile(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "prov-e2e-apply", IsActive: true, DevicesLimit: 1, TrafficLimit: 2048}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node := &database.Node{Name: "prov-apply-node", Type: database.NodeType3xUI, IsActive: true, Host: "http://pa", APIToken: "t", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node.ID}).Error)

	expiresAt := time.Now().UTC().Add(12 * time.Hour).Truncate(time.Minute)
	sub := &database.Subscription{TelegramID: 994002, Username: "apply-user", ClientID: "apply-client", SubscriptionID: "apply-sub", Status: "active", PlanID: plan.ID, ExpiresAt: &expiresAt}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node.ID, Status: database.SyncStatusPendingUpdate}))

	reader := &testutil.XUIClient{}
	reader.GetClientByEmailFunc = func(context.Context, string) (*xui.ClientRecord, error) {
		return &xui.ClientRecord{Client: xui.ClientConfig{
			Reset:           14,
			ResetDay:        20,
			ResetMax:        5,
			TrafficReset:    "daily",
			TrafficResetDay: 15,
		}}, nil
	}

	mockVPN := &mockVPNClient{}
	svc := NewSyncService(db, NodeClients{node.ID: {Provision: mockVPN, Reader: reader}}, []database.Node{*node})
	require.NoError(t, svc.SyncSubscription(ctx, sub.ID))

	require.True(t, mockVPN.updateCalled)
	assert.Equal(t, config.SubscriptionResetDay, mockVPN.updateProvision.ResetDays,
		"target plan reset interval must replace the previous profile")
	assert.Equal(t, 0, mockVPN.updateProvision.ResetDay)
	assert.Equal(t, 0, mockVPN.updateProvision.ResetMax)
	assert.Equal(t, "monthly", mockVPN.updateProvision.TrafficReset,
		"target plan periodic reset must replace the previous profile")
	assert.Equal(t, 1, mockVPN.updateProvision.TrafficResetDay)
	assert.Equal(t, plan.TrafficLimit, mockVPN.updateProvision.TrafficBytes)
	assert.Equal(t, expiresAt, mockVPN.updateProvision.ExpiryTime)

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, database.SyncStatusActive, rows[0].Status)
}

// TestSyncService_SyncSubscription_PendingUpdate_MissingClientThenCreate
// runs the fallback end-to-end: after the pending_add re-queue the next pass
// creates the client and marks the node active.
func TestSyncService_SyncSubscription_PendingUpdate_MissingClientThenCreate(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "prov-e2e-fallback", IsActive: true, DevicesLimit: 1, TrafficLimit: 2048}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node := &database.Node{Name: "prov-fallback-node", Type: database.NodeType3xUI, IsActive: true, Host: "http://pf", APIToken: "t", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node.ID}).Error)

	sub := &database.Subscription{TelegramID: 994004, Username: "fb-user", ClientID: "fb-client", SubscriptionID: "fb-sub", Status: "active", PlanID: plan.ID, ExpiresAt: testutil.PtrTime(time.Now().UTC().Add(12 * time.Hour))}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node.ID, Status: database.SyncStatusPendingUpdate}))

	mockVPN := &mockVPNClient{updateError: fmt.Errorf("%w: client not found", vpn.ErrSubscriptionNotFound)}
	svc := NewSyncService(db, NodeClients{node.ID: {Provision: mockVPN}}, []database.Node{*node})

	// Pass 1: update discovers the missing client, re-queues pending_add.
	require.NoError(t, svc.SyncSubscription(ctx, sub.ID))
	assert.True(t, mockVPN.updateCalled, "update is attempted first and reports the missing client")
	assert.False(t, mockVPN.createCalled, "create runs on the next pass, not in the same one")

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, database.SyncStatusPendingAdd, rows[0].Status)
	assert.Zero(t, rows[0].RetryCount, "the status transition resets retry metadata")
	assert.Nil(t, rows[0].RetryAt)
	assert.Nil(t, rows[0].LastError)

	// Pass 2: the create path provisions the client fresh.
	mockVPN.updateError = nil
	require.NoError(t, svc.SyncSubscription(ctx, sub.ID))

	assert.True(t, mockVPN.createCalled, "the re-queued node must be provisioned by the create path")

	rows, err = db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, database.SyncStatusActive, rows[0].Status)
	assert.Zero(t, rows[0].RetryCount)
}

func TestSyncService_RevokedPendingProvisioningIsRemoved(t *testing.T) {
	t.Parallel()

	for _, status := range []database.SyncStatus{database.SyncStatusPendingAdd, database.SyncStatusPendingUpdate} {
		for _, background := range []bool{false, true} {
			name := string(status) + "/immediate"
			if background {
				name = string(status) + "/background"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()

				ctx := context.Background()
				db, err := testutil.NewTestDatabaseService(t)
				require.NoError(t, err)
				node := &database.Node{Name: "revoked-node", Type: database.NodeType3xUI, IsActive: true, Host: "http://revoked", InboundIDs: `[1]`}
				require.NoError(t, db.GetDB().WithContext(ctx).Create(node).Error)
				plan := &database.Plan{Name: "revoked-plan", DevicesLimit: 1}
				require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)
				sub := &database.Subscription{
					TelegramID: 9201, Username: "revoked-user", ClientID: "revoked-client",
					SubscriptionID: "revoked-sub", Status: string(database.SubscriptionStatusRevoked), PlanID: plan.ID,
				}
				require.NoError(t, db.CreateSubscription(ctx, sub, ""))
				due := time.Now().UTC().Add(-time.Minute)
				require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{
					SubscriptionID: sub.ID, NodeID: node.ID, Status: status, RetryCount: 4, RetryAt: &due,
				}))

				// A transient network failure at deletion: retryable by the
				// policy, so the removal ladders (fresh retry sequence from 0).
				deleteErr := &net.OpError{Op: "dial", Err: errors.New("VPN node temporarily unavailable")}
				client := &mockVPNClient{deleteError: deleteErr}
				// Removal must use the current DB node even without a runtime snapshot.
				svc := NewSyncService(db, NodeClients{node.ID: {Provision: client}}, nil)
				sync := func() error {
					if background {
						return svc.SyncPendingNodes(ctx)
					}
					return svc.SyncSubscription(ctx, sub.ID)
				}
				err = sync()
				if background {
					require.ErrorIs(t, err, deleteErr)
				} else {
					require.NoError(t, err, "immediate external sync remains best-effort")
				}
				assert.True(t, client.deleteCalled)
				assert.Equal(t, sub.ClientID, client.deleteProvision.ClientID)
				assert.False(t, client.createCalled)
				assert.False(t, client.updateCalled)
				assert.False(t, client.resetTrafficCalled)

				bindings, err := db.GetBySubscriptionID(ctx, sub.ID)
				require.NoError(t, err)
				require.Len(t, bindings, 1)
				assert.Equal(t, database.SyncStatusPendingRemove, bindings[0].Status)
				assert.Equal(t, 1, bindings[0].RetryCount, "removal starts a fresh retry sequence")
				require.NotNil(t, bindings[0].RetryAt)
				require.NotNil(t, bindings[0].LastError)
				assert.Contains(t, *bindings[0].LastError, deleteErr.Error())

				// Make the persisted deletion due and let the next scan finish it.
				require.NoError(t, db.UpdateRetry(ctx, sub.ID, node.ID, bindings[0].RetryCount, &due, bindings[0].LastError))
				client.deleteError = nil
				client.deleteCalled = false
				require.NoError(t, sync())
				assert.True(t, client.deleteCalled)
				assert.False(t, client.createCalled)
				assert.False(t, client.updateCalled)
				bindings, err = db.GetBySubscriptionID(ctx, sub.ID)
				require.NoError(t, err)
				assert.Empty(t, bindings)
				stored, err := db.GetByID(ctx, sub.ID)
				require.NoError(t, err)
				assert.Equal(t, string(database.SubscriptionStatusRevoked), stored.Status)
			})
		}
	}
}

func TestSyncService_RevokedRemovalQueueFailure(t *testing.T) {
	t.Parallel()

	for _, queueErr := range []error{errors.New("DB write failed"), context.Canceled, context.DeadlineExceeded} {
		t.Run(queueErr.Error(), func(t *testing.T) {
			t.Parallel()

			var queued, retried, deleted []uint
			db := testutil.NewServiceStoreFake()
			db.UpdateSubscriptionNodeStatusFunc = func(_ context.Context, _ uint, nodeID uint, status database.SyncStatus) error {
				assert.Equal(t, database.SyncStatusPendingRemove, status)
				queued = append(queued, nodeID)
				if nodeID == 1 {
					return queueErr
				}
				return nil
			}
			db.UpdateRetryFunc = func(_ context.Context, _, nodeID uint, _ int, _ *time.Time, _ *string) error {
				retried = append(retried, nodeID)
				return nil
			}
			db.GetNodeByIDFunc = func(_ context.Context, nodeID uint) (*database.Node, error) {
				assert.Equal(t, uint(2), nodeID, "a failed queue write must prevent external sync")
				return &database.Node{ID: nodeID, IsActive: true}, nil
			}
			db.DeleteSubscriptionNodeFunc = func(_ context.Context, _, nodeID uint) error {
				deleted = append(deleted, nodeID)
				return nil
			}
			failedClient, nextClient := &mockVPNClient{}, &mockVPNClient{}
			svc := NewSyncService(db, NodeClients{1: {Provision: failedClient}, 2: {Provision: nextClient}}, []database.Node{
				{ID: 1, Type: database.NodeType3xUI}, {ID: 2, Type: database.NodeType3xUI},
			})
			sub := &database.Subscription{ID: 42, Status: string(database.SubscriptionStatusRevoked)}
			err := svc.syncNodes(context.Background(), sub, []database.SubscriptionNode{
				{SubscriptionID: sub.ID, NodeID: 1, Status: database.SyncStatusPendingAdd},
				{SubscriptionID: sub.ID, NodeID: 2, Status: database.SyncStatusPendingUpdate},
			})
			require.ErrorIs(t, err, queueErr)
			assert.False(t, failedClient.createCalled)
			assert.False(t, failedClient.updateCalled)
			assert.False(t, failedClient.deleteCalled)
			assert.False(t, nextClient.createCalled)
			assert.False(t, nextClient.updateCalled)
			if errors.Is(queueErr, context.Canceled) || errors.Is(queueErr, context.DeadlineExceeded) {
				assert.Equal(t, []uint{1}, queued)
				assert.Empty(t, retried)
				assert.Empty(t, deleted)
				assert.False(t, nextClient.deleteCalled)
			} else {
				assert.Equal(t, []uint{1, 2}, queued)
				assert.Equal(t, []uint{1}, retried)
				assert.Equal(t, []uint{2}, deleted)
				assert.True(t, nextClient.deleteCalled)
			}
		})
	}
}

func TestSyncService_SyncSubscription_PendingUpdate_SendsProvisionAndActivates(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "premium-update-plan", IsActive: true, DevicesLimit: 2, TrafficLimit: 8192}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node := &database.Node{Name: "pending-update-node", Type: database.NodeType3xUI, IsActive: true, Host: "http://update", APIToken: "token", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node.ID}).Error)

	expiresAt := time.Now().UTC().Add(12 * time.Hour).Truncate(time.Minute)
	sub := &database.Subscription{TelegramID: 994001, Username: "update-user", ClientID: "update-client", SubscriptionID: "update-sub", Status: "active", PlanID: plan.ID, ExpiresAt: &expiresAt}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node.ID, Status: database.SyncStatusPendingUpdate}))

	client := &mockVPNClient{}
	svc := NewSyncService(db, NodeClients{node.ID: {Provision: client}}, []database.Node{*node})
	require.NoError(t, svc.SyncSubscription(ctx, sub.ID))

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, database.SyncStatusActive, rows[0].Status)
	assert.Equal(t, 0, rows[0].RetryCount)
	require.True(t, client.updateCalled)
	assert.Equal(t, sub.ClientID, client.updateProvision.ClientID)
	assert.Equal(t, XUIEmail(sub.Username, sub.TelegramID), client.updateProvision.Username)
	assert.Equal(t, XUIEmail(sub.Username, sub.TelegramID), client.updateProvision.CurrentEmail, "CurrentEmail must identify the existing client on the panel")
	assert.Equal(t, sub.SubscriptionID, client.updateProvision.SubID)
	assert.Equal(t, sub.TelegramID, client.updateProvision.TgID, "update must carry the Telegram id")
	assert.Equal(t, plan.TrafficLimit, client.updateProvision.TrafficBytes)
	// Node has no panel reader in this setup, so the update path writes the
	// product default profile explicitly (no readerless -1 sentinel anymore).
	assert.Equal(t, config.SubscriptionResetDay, client.updateProvision.ResetDays)
	assert.Equal(t, "monthly", client.updateProvision.TrafficReset)
	assert.Equal(t, 1, client.updateProvision.TrafficResetDay)
	assert.Equal(t, 0, client.updateProvision.ResetMax)
	assert.Equal(t, expiresAt, client.updateProvision.ExpiryTime)
	assert.True(t, client.resetTrafficCalled, "ResetTraffic must be called after UpdateSubscription")

	// Unlimited plan change (free→premium): provision must carry totalGB=0 and
	// the post-update ResetTraffic stays unconditional regardless of direction.
	unlimitedPlan := &database.Plan{Name: "premium-unlimited-update", IsActive: true, DevicesLimit: 2, TrafficLimit: 0}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(unlimitedPlan).Error)
	unlimSub := &database.Subscription{TelegramID: 994005, Username: "unlim-update-user", ClientID: "unlim-update-client", SubscriptionID: "unlim-update-sub", Status: "active", PlanID: unlimitedPlan.ID, ExpiresAt: &expiresAt}
	require.NoError(t, db.CreateSubscription(ctx, unlimSub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: unlimSub.ID, NodeID: node.ID, Status: database.SyncStatusPendingUpdate}))

	unlimClient := &mockVPNClient{}
	svc = NewSyncService(db, NodeClients{node.ID: {Provision: unlimClient}}, []database.Node{*node})
	require.NoError(t, svc.SyncSubscription(ctx, unlimSub.ID))

	assert.True(t, unlimClient.updateCalled)
	assert.Equal(t, int64(0), unlimClient.updateProvision.TrafficBytes, "unlimited plan must provision totalGB=0")
	assert.True(t, unlimClient.resetTrafficCalled, "ResetTraffic is unconditional on plan change (free→premium)")
}

func TestSyncService_ApplyPlanToSubscription_MarksUpdatesAndReconcilesMembership(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "apply-plan", IsActive: true, DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	oldNode := &database.Node{Name: "apply-old", Type: database.NodeType3xUI, IsActive: true, Host: "http://old", APIToken: "old", InboundIDs: `[1]`}
	targetNode := &database.Node{Name: "apply-target", Type: database.NodeType3xUI, IsActive: true, Host: "http://target", APIToken: "target", InboundIDs: `[1]`}

	require.NoError(t, db.GetDB().WithContext(ctx).Create(oldNode).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(targetNode).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: targetNode.ID}).Error)

	expiresAt := time.Now().UTC().Add(24 * time.Hour)
	sub := &database.Subscription{TelegramID: 994002, Username: "apply-user", ClientID: "apply-client", SubscriptionID: "apply-sub", Status: "active", PlanID: plan.ID, ExpiresAt: &expiresAt}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: oldNode.ID, Status: database.SyncStatusActive}))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: targetNode.ID, Status: database.SyncStatusActive}))

	svc := NewSyncService(db, NodeClients{}, []database.Node{*oldNode, *targetNode})
	require.NoError(t, svc.ApplyPlanToSubscription(ctx, sub.ID))

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)

	statusByNode := make(map[uint]database.SyncStatus, len(rows))
	for _, row := range rows {
		statusByNode[row.NodeID] = row.Status
	}

	assert.Equal(t, database.SyncStatusPendingRemove, statusByNode[oldNode.ID])
	assert.Equal(t, database.SyncStatusPendingUpdate, statusByNode[targetNode.ID])
}

// Tests for the shared subscription_nodes reconciliation core
// (plan_reconcile.go) across both entry points:
//   - background best-effort: ApplyPlanToSubscription (plan from sub.PlanID);
//   - transactional fail-fast: ApplyPlanToSubscriptionInTx (explicit planID).
//
// The parity test pins the invariant that both paths produce identical
// subscription_nodes end states for the same fixture. The tx tests close the
// historical coverage gap: ApplyPlanToSubscriptionInTx previously had a
// duplicated state machine exercised only indirectly via CAS tests.

type parityFixture struct {
	plan  *database.Plan
	nodes map[string]*database.Node
}

// createParityFixture creates a plan with three target nodes and three
// out-of-plan nodes.
func createParityFixture(t *testing.T, db *database.Service, planName string) parityFixture {
	t.Helper()

	ctx := context.Background()

	plan := &database.Plan{Name: planName, IsActive: true, DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	nodes := make(map[string]*database.Node, 7)
	for i, name := range []string{"in1", "in2", "in3", "in4", "out1", "out2", "out3"} {
		node := &database.Node{
			Name:       planName + "-" + name,
			Type:       database.NodeType3xUI,
			IsActive:   true,
			Host:       "http://" + name,
			APIToken:   name,
			InboundIDs: fmt.Sprintf(`[%d]`, i+1),
		}
		require.NoError(t, db.GetDB().WithContext(ctx).Create(node).Error)
		nodes[name] = node
	}

	for _, name := range []string{"in1", "in2", "in3", "in4"} {
		require.NoError(t, db.GetDB().WithContext(ctx).
			Create(&database.PlanNode{PlanID: plan.ID, NodeID: nodes[name].ID}).Error)
	}

	return parityFixture{plan: plan, nodes: nodes}
}

// createParitySubscription creates an active subscription on the fixture plan
// with the full pre-state covering every transition of the table:
//
//	in1 active          ∈ target → mark step → pending_update (retry reset)
//	in2 pending_remove  ∈ target → reactivated → pending_add (retry reset)
//	in3 pending_add     ∈ target → no transition (retry fields KEPT dirty)
//	in4 (no record)     ∈ target → INSERT pending_add
//	out1 active         ∉ target → pending_remove (retry reset)
//	out2 pending_add    ∉ target → pending_remove (retry reset)
//	out3 pending_update ∉ target → pending_remove (retry reset)
//
// out3 needs an extra node because the fixture only wires in1..in4 into the plan.
func createParitySubscription(t *testing.T, db *database.Service, fx parityFixture, telegramID int64, status string) *database.Subscription {
	t.Helper()

	ctx := context.Background()

	expiresAt := time.Now().UTC().Add(24 * time.Hour)
	sub := &database.Subscription{
		TelegramID:     telegramID,
		Username:       fmt.Sprintf("parity-user-%d", telegramID),
		ClientID:       fmt.Sprintf("parity-client-%d", telegramID),
		SubscriptionID: fmt.Sprintf("parity-sub-%d", telegramID),
		Status:         status,
		PlanID:         fx.plan.ID,
		ExpiresAt:      &expiresAt,
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))

	dirtyRetryAt := time.Now().UTC().Add(-time.Hour)
	dirtyLastError := "stale provisioning error"

	// out3 pending_update also carries dirty retry fields.
	dirty := func(status database.SyncStatus, node *database.Node) *database.SubscriptionNode {
		retryAt := dirtyRetryAt
		lastError := dirtyLastError

		return &database.SubscriptionNode{
			SubscriptionID: sub.ID,
			NodeID:         node.ID,
			Status:         status,
			RetryCount:     3,
			RetryAt:        &retryAt,
			LastError:      &lastError,
		}
	}

	require.NoError(t, db.CreateSubscriptionNode(ctx, dirty(database.SyncStatusActive, fx.nodes["in1"])))
	require.NoError(t, db.CreateSubscriptionNode(ctx, dirty(database.SyncStatusPendingRemove, fx.nodes["in2"])))
	require.NoError(t, db.CreateSubscriptionNode(ctx, dirty(database.SyncStatusPendingAdd, fx.nodes["in3"])))
	require.NoError(t, db.CreateSubscriptionNode(ctx, dirty(database.SyncStatusActive, fx.nodes["out1"])))
	require.NoError(t, db.CreateSubscriptionNode(ctx, dirty(database.SyncStatusPendingAdd, fx.nodes["out2"])))
	require.NoError(t, db.CreateSubscriptionNode(ctx, dirty(database.SyncStatusPendingUpdate, fx.nodes["out3"])))

	return sub
}

// loadNodeStates reads subscription_nodes rows for a subscription keyed by node ID.
func loadNodeStates(t *testing.T, db *database.Service, subscriptionID uint) map[uint]database.SubscriptionNode {
	t.Helper()

	rows, err := db.GetBySubscriptionID(context.Background(), subscriptionID)
	require.NoError(t, err)

	states := make(map[uint]database.SubscriptionNode, len(rows))
	for _, row := range rows {
		states[row.NodeID] = row
	}

	return states
}

// assertParityEndState asserts the expected end state of the shared fixture:
// identical transitions for both entry points, retry fields reset on every
// transition and preserved where no transition happened.
func assertParityEndState(t *testing.T, states map[uint]database.SubscriptionNode, fx parityFixture) {
	t.Helper()

	want := map[string]database.SyncStatus{
		"in1":  database.SyncStatusPendingUpdate, // mark: active ∈ target
		"in2":  database.SyncStatusPendingAdd,    // pending_remove ∈ target → reactivated
		"in3":  database.SyncStatusPendingAdd,    // pending_add ∈ target → no transition
		"in4":  database.SyncStatusPendingAdd,    // no record → INSERT pending_add
		"out1": database.SyncStatusPendingRemove, // active ∉ target
		"out2": database.SyncStatusPendingRemove, // pending_add ∉ target
		"out3": database.SyncStatusPendingRemove, // pending_update ∉ target
	}
	for name, status := range want {
		node := fx.nodes[name]
		row, ok := states[node.ID]
		require.True(t, ok, "node %s must have a subscription_nodes row", name)
		assert.Equal(t, status, row.Status, "node %s", name)
	}

	// Retry fields reset on every transition.
	transitioned := []string{"in1", "in2", "in4", "out1", "out2", "out3"}
	for _, name := range transitioned {
		row := states[fx.nodes[name].ID]
		assert.Zero(t, row.RetryCount, "node %s retry_count must be reset", name)
		assert.Nil(t, row.RetryAt, "node %s retry_at must be reset", name)
		assert.Nil(t, row.LastError, "node %s last_error must be reset", name)
	}

	// in3 keeps its dirty retry fields: pending_add ∈ target is NOT a transition.
	in3 := states[fx.nodes["in3"].ID]
	assert.Equal(t, 3, in3.RetryCount, "pending_add in target must keep retry_count")
	assert.NotNil(t, in3.RetryAt, "pending_add in target must keep retry_at")
	assert.NotNil(t, in3.LastError, "pending_add in target must keep last_error")
}

// TestApplyPlan_Parity_BackgroundAndTxSameEndState runs the same fixture
// through both entry points and requires identical subscription_nodes end
// states, including the retry-field resets.
func TestApplyPlan_Parity_BackgroundAndTxSameEndState(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	fx := createParityFixture(t, db, "parity-plan")

	bgSub := createParitySubscription(t, db, fx, 990001, "active")
	txSub := createParitySubscription(t, db, fx, 990002, "active")

	svc := NewSyncService(db, NodeClients{}, nil)

	// Background path: lock + revoked guard + joined errors; plan from sub.PlanID.
	require.NoError(t, svc.ApplyPlanToSubscription(ctx, bgSub.ID))

	// Tx path: fail-fast; plan passed explicitly.
	require.NoError(t, svc.ApplyPlanToSubscriptionInTx(ctx, db.GetDB(), txSub.ID, fx.plan.ID))

	bgStates := loadNodeStates(t, db, bgSub.ID)
	txStates := loadNodeStates(t, db, txSub.ID)

	assertParityEndState(t, bgStates, fx)
	assertParityEndState(t, txStates, fx)

	// Both paths must land on the exact same state per node.
	require.Len(t, txStates, len(bgStates))
	for nodeID, bgRow := range bgStates {
		txRow, ok := txStates[nodeID]
		require.True(t, ok, "tx path is missing node %d", nodeID)
		assert.Equal(t, bgRow.Status, txRow.Status, "node %d", nodeID)
		assert.Equal(t, bgRow.RetryCount, txRow.RetryCount, "node %d", nodeID)
		// The two subscriptions hold independent pre-state timestamps, so
		// no-transition nodes (dirty retry fields kept) can only be compared
		// by nil-ness, not by value.
		assert.Equal(t, bgRow.RetryAt == nil, txRow.RetryAt == nil, "node %d retry_at nil-ness", nodeID)
		assert.Equal(t, bgRow.LastError == nil, txRow.LastError == nil, "node %d last_error nil-ness", nodeID)
	}
}

// TestApplyPlanToSubscriptionInTx_Transitions pins the tx-side behavior of
// every transition in the shared table (the historical coverage gap).
func TestApplyPlanToSubscriptionInTx_Transitions(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	fx := createParityFixture(t, db, "tx-transitions-plan")
	sub := createParitySubscription(t, db, fx, 990003, "active")

	svc := NewSyncService(db, NodeClients{}, nil)
	require.NoError(t, svc.ApplyPlanToSubscriptionInTx(ctx, db.GetDB(), sub.ID, fx.plan.ID))

	assertParityEndState(t, loadNodeStates(t, db, sub.ID), fx)
}

// TestApplyPlanToSubscriptionInTx_AddCreatesPendingAddWithCleanRetry isolates
// the ADD branch for a node without an existing record.
func TestApplyPlanToSubscriptionInTx_AddCreatesPendingAddWithCleanRetry(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	fx := createParityFixture(t, db, "tx-add-plan")

	sub := &database.Subscription{
		TelegramID: 990011, Username: "tx-add-user", ClientID: "tx-add-client",
		SubscriptionID: "tx-add-sub", Status: "active", PlanID: fx.plan.ID,
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))

	svc := NewSyncService(db, NodeClients{}, nil)
	require.NoError(t, svc.ApplyPlanToSubscriptionInTx(ctx, db.GetDB(), sub.ID, fx.plan.ID))

	states := loadNodeStates(t, db, sub.ID)
	for _, name := range []string{"in1", "in2", "in3", "in4"} {
		row, ok := states[fx.nodes[name].ID]
		require.True(t, ok, "node %s must exist", name)
		assert.Equal(t, database.SyncStatusPendingAdd, row.Status, "node %s", name)
		assert.Zero(t, row.RetryCount)
		assert.Nil(t, row.RetryAt)
		assert.Nil(t, row.LastError)
	}
}

// TestApplyPlanToSubscriptionInTx_FailFastRollsBackAll pins the fail-fast
// contract: the first write error aborts reconciliation, and the outer
// transaction rollback leaves subscription_nodes completely unchanged.
func TestApplyPlanToSubscriptionInTx_FailFastRollsBackAll(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	fx := createParityFixture(t, db, "tx-failfast-plan")
	sub := createParitySubscription(t, db, fx, 990012, "active")

	before := loadNodeStates(t, db, sub.ID)

	// Fail the only ADD-path create: node in4 has no record, so the core
	// issues an INSERT (Create) for it. All other transitions go through
	// UPDATEs (mark step, reactivation, pending_remove).
	err = db.GetDB().Callback().Create().Before("gorm:create").Register("test_fail_tx_create", func(tx *gorm.DB) {
		dest, ok := tx.Statement.Dest.(*database.SubscriptionNode)
		if ok && dest.NodeID == fx.nodes["in4"].ID {
			_ = tx.AddError(fmt.Errorf("boom: injected create failure"))
		}
	})
	require.NoError(t, err)
	t.Cleanup(func() { db.GetDB().Callback().Create().Remove("test_fail_tx_create") })

	outer := db.GetDB().Begin()
	require.NoError(t, outer.Error)

	svc := NewSyncService(db, NodeClients{}, nil)
	err = svc.ApplyPlanToSubscriptionInTx(ctx, outer, sub.ID, fx.plan.ID)
	require.Error(t, err, "fail-fast must surface the first write error")
	assert.Contains(t, err.Error(), "boom: injected create failure")

	require.NoError(t, outer.Rollback().Error)

	after := loadNodeStates(t, db, sub.ID)
	require.Len(t, after, len(before), "rollback must leave no new rows")
	for nodeID, beforeRow := range before {
		afterRow, ok := after[nodeID]
		require.True(t, ok, "rollback must not delete existing rows (node %d)", nodeID)
		assert.Equal(t, beforeRow.Status, afterRow.Status, "node %d", nodeID)
		assert.Equal(t, beforeRow.RetryCount, afterRow.RetryCount, "node %d", nodeID)
		assert.Equal(t, beforeRow.RetryAt, afterRow.RetryAt, "node %d", nodeID)
		assert.Equal(t, beforeRow.LastError, afterRow.LastError, "node %d", nodeID)
	}
}

// TestApplyPlanToSubscriptionInTx_RevokedSubscriptionIsStillReconciled pins
// the deliberate asymmetry: the tx path has NO revoked guard. A payment CAS
// moves the subscription to active before applyPlan, so paying reactivates a
// revoked subscription and the tx path must still reconcile it.
func TestApplyPlanToSubscriptionInTx_RevokedSubscriptionIsStillReconciled(t *testing.T) {
	t.Parallel()

	ctx := context.Background()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	fx := createParityFixture(t, db, "tx-revoked-plan")
	sub := createParitySubscription(t, db, fx, 990013, string(database.SubscriptionStatusRevoked))

	svc := NewSyncService(db, NodeClients{}, nil)
	require.NoError(t, svc.ApplyPlanToSubscriptionInTx(ctx, db.GetDB(), sub.ID, fx.plan.ID))

	// Behavior check: revoked subscription still gets the full transition
	// set, including pending_remove for nodes outside the plan.
	states := loadNodeStates(t, db, sub.ID)
	for _, name := range []string{"out1", "out2", "out3"} {
		row, ok := states[fx.nodes[name].ID]
		require.True(t, ok, "node %s must exist", name)
		assert.Equal(t, database.SyncStatusPendingRemove, row.Status, "node %s", name)
	}
	assert.Equal(t, database.SyncStatusPendingAdd, states[fx.nodes["in2"].ID].Status)
	assert.Equal(t, database.SyncStatusPendingAdd, states[fx.nodes["in4"].ID].Status)
}

// TestApplyPlanToSubscriptionInTx_NilTransaction pins the nil-tx guard.
func TestApplyPlanToSubscriptionInTx_NilTransaction(t *testing.T) {
	t.Parallel()

	svc := NewSyncService(nil, NodeClients{}, nil)

	err := svc.ApplyPlanToSubscriptionInTx(context.Background(), nil, 1, 2)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "nil transaction")
}

// Тест поведения: нода, которая снова отвечает на Ping, освобождает свои
// запаркованные биндинги — иначе подписка остаётся без провизии навсегда.
func TestSyncPendingNodes_ReleasesParkedBindingsWhenNodeRecovers(t *testing.T) {
	t.Parallel()

	db := testutil.NewServiceStoreFake()

	var releasedNodeID uint

	db.GetNodesWithParkedSyncFunc = func(context.Context, time.Time) ([]uint, error) {
		return []uint{7}, nil
	}
	db.ReleaseParkedNodesOnNodeFunc = func(_ context.Context, nodeID uint, _ time.Time, _ int) (int64, error) {
		releasedNodeID = nodeID

		return 3, nil
	}
	db.CountSubscriptionNodesByStatusFunc = func(context.Context) (map[string]int64, error) {
		return map[string]int64{}, nil
	}
	db.CountParkedSubscriptionNodesFunc = func(context.Context, time.Time) (int64, error) {
		return 0, nil
	}

	node := database.Node{ID: 7, Name: "recovered", IsActive: true, Host: "http://n7", APIToken: "t"}
	reader := &testutil.XUIClient{PingFunc: func(context.Context) error { return nil }}

	svc := NewSyncService(db, NodeClients{7: {Reader: reader}}, []database.Node{node})

	require.NoError(t, svc.SyncPendingNodes(context.Background()))
	assert.Equal(t, uint(7), releasedNodeID, "запаркованные биндинги должны быть освобождены после успешного Ping")
}

// Тест поведения: пока панель не отвечает, парковка сохраняется — повторять
// отказ бессмысленно, а освобождение вернуло бы бесконечный цикл ретраев.
func TestSyncPendingNodes_KeepsParkedBindingsWhenNodeStillDown(t *testing.T) {
	t.Parallel()

	db := testutil.NewServiceStoreFake()

	var releaseCalled bool

	db.GetNodesWithParkedSyncFunc = func(context.Context, time.Time) ([]uint, error) {
		return []uint{7}, nil
	}
	db.ReleaseParkedNodesOnNodeFunc = func(context.Context, uint, time.Time, int) (int64, error) {
		releaseCalled = true

		return 0, nil
	}
	db.CountSubscriptionNodesByStatusFunc = func(context.Context) (map[string]int64, error) {
		return map[string]int64{}, nil
	}
	db.CountParkedSubscriptionNodesFunc = func(context.Context, time.Time) (int64, error) {
		return 1, nil
	}

	node := database.Node{ID: 7, Name: "down", IsActive: true, Host: "http://n7", APIToken: "t"}
	reader := &testutil.XUIClient{PingFunc: func(context.Context) error { return errors.New("connection refused") }}

	svc := NewSyncService(db, NodeClients{7: {Reader: reader}}, []database.Node{node})

	require.NoError(t, svc.SyncPendingNodes(context.Background()))
	assert.False(t, releaseCalled, "пока Ping падает, биндинги не освобождаются")
}

// Тест поведения: снимок доступности нод строится по пингам активных нод с
// читаемой панелью — /readyz должен видеть упавшую ноду.
func TestSyncPendingNodes_ReportsNodeHealth(t *testing.T) {
	t.Parallel()

	db := testutil.NewServiceStoreFake()
	db.CountSubscriptionNodesByStatusFunc = func(context.Context) (map[string]int64, error) {
		return map[string]int64{}, nil
	}

	upNode := database.Node{ID: 1, Name: "up-node", IsActive: true, Host: "http://up", APIToken: "t"}
	downNode := database.Node{ID: 2, Name: "down-node", IsActive: true, Host: "http://down", APIToken: "t"}
	disabledNode := database.Node{ID: 3, Name: "disabled-node", IsActive: false, Host: "http://off", APIToken: "t"}
	proxmanNode := database.Node{ID: 4, Name: "proxman-node", IsActive: true, Host: "http://prox", APIToken: "t"}

	clients := NodeClients{
		1: {Reader: &testutil.XUIClient{}},
		2: {Reader: &testutil.XUIClient{PingFunc: func(context.Context) error { return errors.New("connection refused") }}},
		3: {Reader: &testutil.XUIClient{}},
		// 4 — без Reader: нода без читаемой панели не проверяется.
		4: {Provision: &mockVPNClient{}},
	}

	svc := NewSyncService(db, clients, []database.Node{upNode, downNode, disabledNode, proxmanNode})

	require.NoError(t, svc.SyncPendingNodes(context.Background()))

	total, down := svc.NodeHealthSnapshot()
	assert.Equal(t, 2, total, "проверяются только активные ноды с читаемой панелью")
	assert.Equal(t, 1, down, "упавшая нода должна попадать в снимок")
}

// Тест поведения: неполный fan-out по инбаундам оставляет биндинг в pending и
// ставит ретрай — узел не паркуется, подписка не остаётся полурабочей.
func TestSyncService_SyncNodes_IncompleteFanoutRetriesInsteadOfParking(t *testing.T) {
	t.Parallel()

	var (
		retryCounts []int
		retryAt     []*time.Time
	)

	db := testutil.NewServiceStoreFake()
	db.GetPlanByIDFunc = func(context.Context, uint) (*database.Plan, error) {
		return &database.Plan{ID: 7, Name: "premium", TrafficLimit: 1024}, nil
	}
	db.UpdateRetryFunc = func(_ context.Context, _, _ uint, retryCount int, at *time.Time, _ *string) error {
		retryCounts = append(retryCounts, retryCount)
		retryAt = append(retryAt, at)

		return nil
	}

	client := &mockVPNClient{createError: fmt.Errorf("create: %w", xui.ErrIncompleteFanout)}
	clients := NodeClients{1: {Provision: client}}

	svc := NewSyncService(db, clients, []database.Node{{ID: 1, Type: database.NodeType3xUI, IsActive: true}})
	sub := &database.Subscription{
		ID:             51,
		PlanID:         7,
		TelegramID:     200,
		Username:       "partial-user",
		ClientID:       "client-51",
		SubscriptionID: "sub-51",
	}

	err := svc.syncNodes(context.Background(), sub, []database.SubscriptionNode{
		{SubscriptionID: 51, NodeID: 1, Status: database.SyncStatusPendingAdd},
	})
	require.Error(t, err)
	require.True(t, client.createCalled)

	require.Len(t, retryCounts, 1)
	assert.Equal(t, 1, retryCounts[0], "ретрай должен быть запланирован, а не пропущен")
	require.Len(t, retryAt, 1)
	require.NotNil(t, retryAt[0])
	assert.True(t, retryAt[0].Before(parkedRetryAt), "узел не должен быть запаркован")
}

func TestReleaseRecoveredNodes_OnlyReleasesLadderExhausted(t *testing.T) {
	t.Parallel()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := &database.Plan{Name: "test-plan-release-gate", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(plan).Error)

	node := &database.Node{Name: "release-gate-node", Type: database.NodeType3xUI, IsActive: true, Host: "http://rg", APIToken: "trg", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(node).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&database.PlanNode{PlanID: plan.ID, NodeID: node.ID}).Error)

	mkSub := func(tg int64, user string) *database.Subscription {
		sub := &database.Subscription{
			TelegramID: tg, Username: user, ClientID: "c-" + user, SubscriptionID: "s-" + user,
			Status: "active", PlanID: plan.ID, ExpiresAt: testutil.PtrTime(time.Now().Add(24 * time.Hour)),
		}
		require.NoError(t, db.CreateSubscription(ctx, sub, ""))
		require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{SubscriptionID: sub.ID, NodeID: node.ID, Status: database.SyncStatusPendingAdd}))

		return sub
	}

	parkedAt := time.Date(9999, 12, 31, 23, 59, 0, 0, time.UTC)
	parkedErr := "terminal panel refusal"

	// Исчерпанный ладдер ретраебельных ошибок (retry_count == maxSyncRetries) —
	// кандидат на освобождение после восстановления ноды.
	exhaustedSub := mkSub(8881, "releasegateexhausted")
	require.NoError(t, db.UpdateRetry(ctx, exhaustedSub.ID, node.ID, maxSyncRetries, &parkedAt, &parkedErr))

	// Терминальный отказ панели (retry_count=0) — не воскрешается доступностью.
	terminalSub := mkSub(8882, "releasegateterminal")
	require.NoError(t, db.UpdateRetry(ctx, terminalSub.ID, node.ID, 0, &parkedAt, &parkedErr))

	svc := NewSyncService(db, NodeClients{node.ID: {Reader: &testutil.XUIClient{}}}, []database.Node{*node})

	svc.releaseRecoveredNodes(ctx)

	exhaustedRows, err := db.GetBySubscriptionID(ctx, exhaustedSub.ID)
	require.NoError(t, err)
	require.Len(t, exhaustedRows, 1)
	assert.Zero(t, exhaustedRows[0].RetryCount)
	assert.Nil(t, exhaustedRows[0].RetryAt, "исчерпавший ладдер биндинг освобождается после восстановления")
	assert.Nil(t, exhaustedRows[0].LastError)

	terminalRows, err := db.GetBySubscriptionID(ctx, terminalSub.ID)
	require.NoError(t, err)
	require.Len(t, terminalRows, 1)
	assert.Equal(t, 0, terminalRows[0].RetryCount)
	require.NotNil(t, terminalRows[0].RetryAt)
	assert.True(t, terminalRows[0].RetryAt.After(time.Now().UTC().AddDate(1, 0, 0)),
		"терминальный отказ остаётся запаркован: доступность ноды не значит, что повтор update исправит отказ")
}

func TestReleaseRecoveredNodes_SkipsPreviouslyHealthyNode(t *testing.T) {
	db := testutil.NewServiceStoreFake()
	db.GetNodesWithParkedSyncFunc = func(context.Context, time.Time) ([]uint, error) { return []uint{7}, nil }
	called := false
	db.ReleaseParkedNodesOnNodeFunc = func(context.Context, uint, time.Time, int) (int64, error) { called = true; return 0, nil }
	svc := NewSyncService(db, NodeClients{7: {Reader: &testutil.XUIClient{}}}, nil)
	previous := map[uint]bool{7: true}
	svc.nodeHealth.Store(&previous)
	svc.releaseRecoveredNodes(context.Background())
	assert.False(t, called)
}
