package database

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// W5: отзыв — переход только статуса, по CAS. Он не может перезаписать поля,
// которые обновила оплата, и не срабатывает повторно.
func TestMarkSubscriptionRevokedCAS_OnlyStatusChanges(t *testing.T) {
	t.Parallel()

	svc := newTestService(t)
	ctx := context.Background()

	plan := &Plan{Name: "cas-revoke", DevicesLimit: 2, TrafficLimit: 1 << 30}
	require.NoError(t, svc.db.WithContext(ctx).Create(plan).Error)

	expiry := time.Now().UTC().AddDate(0, 0, 30).Truncate(time.Second)
	sub := &Subscription{
		TelegramID: 880011, ClientID: "c-cas-revoke", SubscriptionID: "s-cas-revoke",
		Status: string(SubscriptionStatusActive), PlanID: plan.ID, ExpiresAt: &expiry,
		PricePaidCents: 5000,
	}
	require.NoError(t, svc.CreateSubscription(ctx, sub, ""))

	applied, err := svc.MarkSubscriptionRevokedCAS(ctx, sub.ID)
	require.NoError(t, err)
	require.True(t, applied)

	stored, err := svc.GetByID(ctx, sub.ID)
	require.NoError(t, err)
	assert.Equal(t, string(SubscriptionStatusRevoked), stored.Status)
	assert.Equal(t, plan.ID, stored.PlanID, "plan must not be rewritten")
	assert.Equal(t, int64(5000), stored.PricePaidCents, "price must not be rewritten")
	require.NotNil(t, stored.ExpiresAt)
	assert.True(t, stored.ExpiresAt.Equal(expiry), "expiry must not be rewritten")

	// Повторный отзыв — no-op, а не ложный успех.
	applied, err = svc.MarkSubscriptionRevokedCAS(ctx, sub.ID)
	require.NoError(t, err)
	assert.False(t, applied)

	// Canceled — тоже не revocable через CAS.
	canceled := &Subscription{
		TelegramID: 880012, ClientID: "c-canceled", SubscriptionID: "s-canceled",
		Status: string(SubscriptionStatusCanceled), PlanID: plan.ID,
	}
	require.NoError(t, svc.CreateSubscription(ctx, canceled, ""))

	applied, err = svc.MarkSubscriptionRevokedCAS(ctx, canceled.ID)
	require.NoError(t, err)
	assert.False(t, applied)
}

// W5: детерминированная «гонка» отзыва и оплаты в обоих порядках коммитов.
// Отзыв не затирает платную активацию, а поздняя оплата не реактивирует
// revoked-подписку.
func TestRevokeAndPayment_Commutative(t *testing.T) {
	t.Parallel()

	svc := newTestService(t)
	ctx := context.Background()

	plan := &Plan{Name: "race-plan", DevicesLimit: 1, TrafficLimit: 1 << 30}
	require.NoError(t, svc.db.WithContext(ctx).Create(plan).Error)

	product := &Product{PlanID: plan.ID, Name: "race-30", DurationDays: 30, PriceCents: 7000, Currency: "RUB", IsActive: true}
	require.NoError(t, svc.db.WithContext(ctx).Create(product).Error)

	newPendingOrder := func(t *testing.T, sub *Subscription) *Order {
		t.Helper()

		order := &Order{
			SubscriptionID: sub.ID, ProductID: product.ID, Status: OrderStatusPending,
			AmountCents: 7000, Currency: "RUB", PaymentProvider: PaymentProviderPlatega,
		}
		require.NoError(t, svc.db.WithContext(ctx).Create(order).Error)

		return order
	}

	// Порядок 1: оплата закоммитилась, затем отзыв. Поля активации выживают.
	paidSub := &Subscription{
		TelegramID: 880021, ClientID: "c-race-1", SubscriptionID: "s-race-1",
		Status: string(SubscriptionStatusActive), PlanID: plan.ID,
	}
	require.NoError(t, svc.CreateSubscription(ctx, paidSub, ""))

	activated, err := svc.ConfirmOrderPaidCAS(ctx, ConfirmPaidOrderParams{
		OrderID: newPendingOrder(t, paidSub).ID, PaidAt: time.Now().UTC(), ActivatedAt: time.Now().UTC(),
		Subscription: paidSub, Product: product,
	})
	require.NoError(t, err)
	require.True(t, activated)

	applied, err := svc.MarkSubscriptionRevokedCAS(ctx, paidSub.ID)
	require.NoError(t, err)
	require.True(t, applied)

	stored, err := svc.GetByID(ctx, paidSub.ID)
	require.NoError(t, err)
	assert.Equal(t, string(SubscriptionStatusRevoked), stored.Status)
	assert.Equal(t, plan.ID, stored.PlanID, "paid activation's plan survives the revoke")
	assert.Equal(t, int64(7000), stored.PricePaidCents, "paid price survives the revoke")
	require.NotNil(t, stored.ExpiresAt)

	// Порядок 2: сначала отзыв, затем поздняя оплата. Подписка остаётся revoked,
	// заказ записывается как оплаченный (деньги пришли) без активации.
	revokedSub := &Subscription{
		TelegramID: 880022, ClientID: "c-race-2", SubscriptionID: "s-race-2",
		Status: string(SubscriptionStatusActive), PlanID: plan.ID,
	}
	require.NoError(t, svc.CreateSubscription(ctx, revokedSub, ""))

	applied, err = svc.MarkSubscriptionRevokedCAS(ctx, revokedSub.ID)
	require.NoError(t, err)
	require.True(t, applied)

	lateOrder := newPendingOrder(t, revokedSub)

	activated, err = svc.ConfirmOrderPaidCAS(ctx, ConfirmPaidOrderParams{
		OrderID: lateOrder.ID, PaidAt: time.Now().UTC(), ActivatedAt: time.Now().UTC(),
		Subscription: revokedSub, Product: product,
	})
	require.NoError(t, err)
	assert.False(t, activated, "a late payment must not reactivate a revoked subscription")

	stored, err = svc.GetByID(ctx, revokedSub.ID)
	require.NoError(t, err)
	assert.Equal(t, string(SubscriptionStatusRevoked), stored.Status)
	assert.Equal(t, plan.ID, stored.PlanID)

	paidOrder, err := svc.GetOrderByID(ctx, lateOrder.ID)
	require.NoError(t, err)
	assert.Equal(t, OrderStatusPaid, paidOrder.Status, "money is recorded even without entitlement")
}

// W5: MarkAllSubscriptionNodesPendingRemove — один оператор: при сбое ни одна
// привязка не меняет статус (нет «половины pending_remove»).
func TestMarkAllSubscriptionNodesPendingRemove_Atomic(t *testing.T) {
	t.Parallel()

	svc := newTestService(t)
	ctx := context.Background()

	plan := &Plan{Name: "atomic-remove", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, svc.db.WithContext(ctx).Create(&plan).Error)

	sub := &Subscription{
		TelegramID: 880031, ClientID: "c-atomic", SubscriptionID: "s-atomic",
		Status: string(SubscriptionStatusActive), PlanID: plan.ID,
	}
	require.NoError(t, svc.CreateSubscription(ctx, sub, ""))

	nodeIDs := make([]uint, 0, 3)
	for i := range 3 {
		node := &Node{Name: fmt.Sprintf("atomic-node-%d", i), IsActive: true, Host: fmt.Sprintf("http://node%d", i)}
		require.NoError(t, svc.CreateNode(ctx, node))
		nodeIDs = append(nodeIDs, node.ID)

		require.NoError(t, svc.CreateSubscriptionNode(ctx, &SubscriptionNode{
			SubscriptionID: sub.ID, NodeID: node.ID, Status: SyncStatusActive,
		}))
	}

	blockingNodeID := nodeIDs[1]

	// Триггер валит UPDATE на второй строке. Если бы привязки писались по одной,
	// первая уже осталась бы pending_remove; единый оператор откатывается весь.
	require.NoError(t, svc.db.WithContext(ctx).Exec(fmt.Sprintf(`
		CREATE TRIGGER fail_node_update BEFORE UPDATE ON subscription_nodes
		WHEN NEW.node_id = %d
		BEGIN SELECT RAISE(ABORT, 'boom'); END`, blockingNodeID)).Error)

	require.Error(t, svc.MarkAllSubscriptionNodesPendingRemove(ctx, sub.ID))

	require.NoError(t, svc.db.WithContext(ctx).Exec(`DROP TRIGGER fail_node_update`).Error)

	for _, sn := range mustNodes(t, svc, sub.ID) {
		assert.Equal(t, SyncStatusActive, sn.Status, "failed bulk update must not touch any row")
	}

	require.NoError(t, svc.MarkAllSubscriptionNodesPendingRemove(ctx, sub.ID))

	for _, sn := range mustNodes(t, svc, sub.ID) {
		assert.Equal(t, SyncStatusPendingRemove, sn.Status)
	}

	// Идемпотентно.
	require.NoError(t, svc.MarkAllSubscriptionNodesPendingRemove(ctx, sub.ID))
}

func mustNodes(t *testing.T, svc *Service, subscriptionID uint) []SubscriptionNode {
	t.Helper()

	rows, err := svc.GetBySubscriptionID(context.Background(), subscriptionID)
	require.NoError(t, err)

	return rows
}
