package service

import (
	"context"
	"testing"
	"time"

	"github.com/kereal/rs8kvn_bot/internal/database"
	"github.com/kereal/rs8kvn_bot/internal/testutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// seedPlanNodesScenario builds plan -> two active nodes with one active
// subscription bound to node A. The sync service has no provisioners on
// purpose: the external phase stays pending, so the assertions can read the
// DB-setup statuses (pending_add / pending_remove) produced by the reconcile.
func seedPlanNodesScenario(t *testing.T) (*database.Service, *SyncService, database.Plan, database.Node, database.Node, database.Subscription) {
	t.Helper()

	db, err := testutil.NewTestDatabaseService(t)
	require.NoError(t, err)

	ctx := context.Background()

	plan := database.Plan{Name: "plan-node-swap", DevicesLimit: 1, TrafficLimit: 1 << 30}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&plan).Error)

	nodeA := database.Node{Name: "node-a", IsActive: true, Host: "http://a:1", InboundIDs: `[1]`}
	nodeB := database.Node{Name: "node-b", IsActive: true, Host: "http://b:1", InboundIDs: `[1]`}
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&nodeA).Error)
	require.NoError(t, db.GetDB().WithContext(ctx).Create(&nodeB).Error)

	_, err = db.ReplacePlanNodes(ctx, plan.ID, []uint{nodeA.ID})
	require.NoError(t, err)

	sub := database.Subscription{
		TelegramID:     4242,
		Username:       "plan-swap",
		ClientID:       "c-plan-swap",
		SubscriptionID: "s-plan-swap",
		Status:         string(database.SubscriptionStatusActive),
		PlanID:         plan.ID,
		ExpiresAt:      testutil.PtrTime(time.Now().Add(24 * time.Hour)),
	}
	require.NoError(t, db.CreateSubscription(ctx, &sub, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{
		SubscriptionID: sub.ID, NodeID: nodeA.ID, Status: database.SyncStatusActive,
	}))

	svc := NewSyncService(db, NodeClients{}, []database.Node{nodeA, nodeB})

	return db, svc, plan, nodeA, nodeB, sub
}

func subscriptionNodeStatuses(t *testing.T, db *database.Service, subscriptionID uint) map[uint]database.SyncStatus {
	t.Helper()

	rows, err := db.GetBySubscriptionID(context.Background(), subscriptionID)
	require.NoError(t, err)

	statuses := make(map[uint]database.SyncStatus, len(rows))
	for _, row := range rows {
		statuses[row.NodeID] = row.Status
	}

	return statuses
}

// Замена набора нод плана переносит существующую активную подписку: старые
// ноды уходят в pending_remove, новые — в pending_add, повтор идемпотентен.
func TestReconcilePlanSubscriptions_MovesActiveSubscription(t *testing.T) {
	t.Parallel()

	db, svc, plan, nodeA, nodeB, sub := seedPlanNodesScenario(t)
	ctx := context.Background()

	_, err := db.ReplacePlanNodes(ctx, plan.ID, []uint{nodeB.ID})
	require.NoError(t, err)
	require.NoError(t, svc.ReconcilePlanSubscriptions(ctx, plan.ID))

	statuses := subscriptionNodeStatuses(t, db, sub.ID)
	require.Len(t, statuses, 2)
	assert.Equal(t, database.SyncStatusPendingRemove, statuses[nodeA.ID])
	assert.Equal(t, database.SyncStatusPendingAdd, statuses[nodeB.ID])

	// Повтор того же набора — no-op: статусы не разъезжаются и дублей нет.
	require.NoError(t, svc.ReconcilePlanSubscriptions(ctx, plan.ID))

	statuses = subscriptionNodeStatuses(t, db, sub.ID)
	require.Len(t, statuses, 2)
	assert.Equal(t, database.SyncStatusPendingRemove, statuses[nodeA.ID])
	assert.Equal(t, database.SyncStatusPendingAdd, statuses[nodeB.ID])

	// Возврат ноды A: pending_remove реактивируется в pending_add без дубля.
	_, err = db.ReplacePlanNodes(ctx, plan.ID, []uint{nodeA.ID})
	require.NoError(t, err)
	require.NoError(t, svc.ReconcilePlanSubscriptions(ctx, plan.ID))

	statuses = subscriptionNodeStatuses(t, db, sub.ID)
	require.Len(t, statuses, 2)
	assert.Equal(t, database.SyncStatusPendingAdd, statuses[nodeA.ID])
	assert.Equal(t, database.SyncStatusPendingRemove, statuses[nodeB.ID])
}

// W5: revoked-подписка с «разъехавшимися» привязками доводится фоновым
// синком до полного удаления: оставшиеся active/pending_add уходят в
// pending_remove и в следующем проходе удаляются с нод.
func TestSyncPendingNodes_FinishesRevokedDeprovision(t *testing.T) {
	t.Parallel()

	db, _, plan, nodeA, nodeB, sub := seedPlanNodesScenario(t)
	ctx := context.Background()

	// Мутируем план мимо воркера, чтобы привязки разъехались, и отзываем подписку.
	_, err := db.ReplacePlanNodes(ctx, plan.ID, []uint{nodeB.ID})
	require.NoError(t, err)
	require.NoError(t, db.GetDB().WithContext(ctx).Model(&database.Subscription{}).
		Where("id = ?", sub.ID).Update("status", string(database.SubscriptionStatusRevoked)).Error)
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{
		SubscriptionID: sub.ID, NodeID: nodeB.ID, Status: database.SyncStatusPendingAdd,
	}))

	clients := NodeClients{
		nodeA.ID: NodeAccess{Provision: &mockVPNClient{}},
		nodeB.ID: NodeAccess{Provision: &mockVPNClient{}},
	}
	svc := NewSyncService(db, clients, []database.Node{nodeA, nodeB})

	// Проход 1: забрать pending_add и перевести оставшиеся active в pending_remove.
	require.NoError(t, svc.SyncPendingNodes(ctx))

	statuses := subscriptionNodeStatuses(t, db, sub.ID)
	for nodeID, status := range statuses {
		assert.Equal(t, database.SyncStatusPendingRemove, status, "node %d must be queued for removal", nodeID)
	}

	// Проход 2: pending_remove обрабатываются и привязки удаляются.
	require.NoError(t, svc.SyncPendingNodes(ctx))

	rows, err := db.GetBySubscriptionID(ctx, sub.ID)
	require.NoError(t, err)
	assert.Empty(t, rows, "revoked subscription must end with no bindings")
}

// Подписки вне плана и неактивные подписки не трогаются.
func TestReconcilePlanSubscriptions_SkipsOtherSubscriptions(t *testing.T) {
	t.Parallel()

	db, svc, plan, _, nodeB, sub := seedPlanNodesScenario(t)
	ctx := context.Background()

	other := database.Subscription{
		TelegramID:     4343,
		Username:       "other-plan",
		ClientID:       "c-other",
		SubscriptionID: "s-other",
		Status:         string(database.SubscriptionStatusRevoked),
		PlanID:         plan.ID,
	}
	require.NoError(t, db.CreateSubscription(ctx, &other, ""))
	require.NoError(t, db.CreateSubscriptionNode(ctx, &database.SubscriptionNode{
		SubscriptionID: other.ID, NodeID: nodeB.ID, Status: database.SyncStatusActive,
	}))

	_, err := db.ReplacePlanNodes(ctx, plan.ID, []uint{nodeB.ID})
	require.NoError(t, err)
	require.NoError(t, svc.ReconcilePlanSubscriptions(ctx, plan.ID))

	// Revoked-подписка пропущена: её привязки не тронуты.
	assert.Equal(t, database.SyncStatusActive, subscriptionNodeStatuses(t, db, other.ID)[nodeB.ID])
	// Активная подписка перенесена.
	assert.Equal(t, database.SyncStatusPendingAdd, subscriptionNodeStatuses(t, db, sub.ID)[nodeB.ID])
}
