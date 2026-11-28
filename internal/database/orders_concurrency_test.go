package database

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Конкурентные регрессии на реальной SQLite (не на fake-хранилище):
// pending-заказ Stars и оплата заказа защищаются от гонок на уровне БД,
// поэтому тесты запускают настоящие параллельные транзакции.

// TestConfirmOrderPaidCAS_ConcurrentOnlyOneActivates — два параллельных CAS на
// одном заказе: активировать должен ровно один, второй — no-op. Оба вызова
// конкурентны в одной БД, поэтому тест ловит потерю обновления и двойную
// запись событий оплаты.
func TestConfirmOrderPaidCAS_ConcurrentOnlyOneActivates(t *testing.T) {
	t.Parallel()

	svc := newTestService(t)
	ctx := context.Background()

	plan := &Plan{Name: "plan-cas-concurrent", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, svc.db.WithContext(ctx).Create(plan).Error)
	product := &Product{PlanID: plan.ID, Name: "1M", DurationDays: 30, PriceCents: 5000, Currency: "RUB", IsActive: true}
	require.NoError(t, svc.db.WithContext(ctx).Create(product).Error)

	sub := createTestSubscription(t, svc, 9701, "cas-concurrent", "client-cas-concurrent")
	sub.PlanID = plan.ID
	require.NoError(t, svc.db.Save(sub).Error)

	order := &Order{
		SubscriptionID: sub.ID, ProductID: product.ID, Status: OrderStatusPending,
		AmountCents: 5000, Currency: "RUB", PaymentProvider: PaymentProviderTelegramStars,
	}
	require.NoError(t, svc.db.WithContext(ctx).Create(order).Error)

	now := time.Now().UTC().Truncate(time.Second)

	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		activated int
		failures  []error
	)

	for range 2 {
		wg.Go(func() {
			// CAS пишет обновлённое состояние подписки в переданный объект
			// (caller-owned state, см. doc ConfirmOrderPaidCAS). Двум горутинам
			// нужны собственные копии: общий объект — гонка «write in place» с
			// «read p.Subscription.ID».
			subCopy := *sub

			ok, err := confirmWithBusyRetry(ctx, svc, order, &subCopy, product, now)

			mu.Lock()
			defer mu.Unlock()

			if err != nil {
				failures = append(failures, err)

				return
			}

			if ok {
				activated++
			}
		})
	}

	wg.Wait()

	require.Empty(t, failures, "concurrent CAS must not fail")
	assert.Equal(t, 1, activated, "exactly one CAS may activate the order")

	stored, err := svc.GetOrderByID(ctx, order.ID)
	require.NoError(t, err)
	assert.Equal(t, OrderStatusPaid, stored.Status)

	confirmed, err := svc.GetAuditLogByEvent(ctx, AuditEventPaymentConfirmed, 10)
	require.NoError(t, err)
	assert.Len(t, confirmed, 1, "payment_confirmed must be written exactly once")

	renewed, err := svc.GetAuditLogByEvent(ctx, AuditEventSubscriptionRenewed, 10)
	require.NoError(t, err)
	assert.Len(t, renewed, 1, "subscription_renewed must be written exactly once")
}

// confirmWithBusyRetry выполняет CAS, повторяя попытку при SQLITE_BUSY.
// SQLite в WAL отдаёт «database is locked» при конкурентной записи двух
// транзакций: это штатная ошибка драйвера, а не потеря обновления. Повтор
// безопасен — CAS идемпотентен по статусу заказа.
func confirmWithBusyRetry(ctx context.Context, svc *Service, order *Order, sub *Subscription, product *Product, now time.Time) (bool, error) {
	var (
		activated bool
		err       error
	)

	for range 5 {
		activated, err = svc.ConfirmOrderPaidCAS(ctx, ConfirmPaidOrderParams{OrderID: order.ID, PaidAt: now, ActivatedAt: now, Subscription: sub, Product: product, ApplyPlan: nil, CallbackAmountCents: 5000, ProviderPaymentID: "charge-concurrent", ProviderFeeCents: nil})
		if err == nil || !strings.Contains(err.Error(), "database is locked") {
			return activated, err
		}

		time.Sleep(50 * time.Millisecond)
	}

	return activated, err
}

// TestFindOrCreatePendingPaymentOrder_ConcurrentStarsCreatesOneOrder —
// параллельные создания Stars-интента (у провайдера нет partial unique index,
// защита даёт pendingMu хранилища) должны дать ровно один pending-заказ.
func TestFindOrCreatePendingPaymentOrder_ConcurrentStarsCreatesOneOrder(t *testing.T) {
	t.Parallel()

	svc := newTestService(t)
	ctx := context.Background()

	plan := &Plan{Name: "plan-stars-pending", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, svc.db.WithContext(ctx).Create(plan).Error)
	product := &Product{PlanID: plan.ID, Name: "Stars", DurationDays: 30, PriceCents: 199, Currency: "XTR", IsActive: true}
	require.NoError(t, svc.db.WithContext(ctx).Create(product).Error)

	sub := createTestSubscription(t, svc, 9702, "stars-pending", "client-stars-pending")
	sub.PlanID = plan.ID
	require.NoError(t, svc.db.Save(sub).Error)

	now := time.Now().UTC().Truncate(time.Second)
	expiresAt := now.Add(15 * time.Minute)

	const callers = 16

	var (
		wg       sync.WaitGroup
		mu       sync.Mutex
		created  int
		orderIDs = map[uint]struct{}{}
		failures []error
	)

	for range callers {
		wg.Go(func() {
			order, wasCreated, err := svc.FindOrCreatePendingPaymentOrder(ctx, sub.ID, product.ID, PaymentProviderTelegramStars, product.PriceCents, product.Currency, &expiresAt, now)

			mu.Lock()
			defer mu.Unlock()

			if err != nil {
				failures = append(failures, err)

				return
			}

			if wasCreated {
				created++
			}

			orderIDs[order.ID] = struct{}{}
		})
	}

	wg.Wait()

	require.Empty(t, failures, "concurrent pending creation must not fail")
	assert.Equal(t, 1, created, "exactly one caller may create the pending order")
	assert.Len(t, orderIDs, 1, "all callers must observe the same pending order")
}

// TestUpdateSubscriptionAdminPlan_DoesNotClobberConcurrentPayment — панельный
// /setplan и оплата пишут одни и те же поля подписки. Раньше AdminSetPlan делал
// read-modify-write через полнострочный UPDATE: оплата, закоммиченная между
// чтением панели и записью, затиралась устаревшим снимком (plan, expiry, price,
// status). Атомарный метод берёт ту же row-lock-транзакцию, что и платежи, и
// не трогает money-поля — оплата между снимком панели и записью сохраняется.
func TestUpdateSubscriptionAdminPlan_DoesNotClobberConcurrentPayment(t *testing.T) {
	t.Parallel()

	svc := newTestService(t)
	ctx := context.Background()

	freePlan := &Plan{Name: "plan-admin-stale-free", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, svc.db.WithContext(ctx).Create(freePlan).Error)
	paidPlan := &Plan{Name: "plan-admin-stale-paid", DevicesLimit: 2, TrafficLimit: 4096}
	require.NoError(t, svc.db.WithContext(ctx).Create(paidPlan).Error)
	product := &Product{PlanID: paidPlan.ID, Name: "AdminStale 30", DurationDays: 30, PriceCents: 5000, Currency: "RUB", IsActive: true}
	require.NoError(t, svc.db.WithContext(ctx).Create(product).Error)

	sub := createTestSubscription(t, svc, 9703, "admin-stale", "client-admin-stale")
	sub.PlanID = freePlan.ID
	require.NoError(t, svc.db.Save(sub).Error)

	order := &Order{
		SubscriptionID: sub.ID, ProductID: product.ID, Status: OrderStatusPending,
		AmountCents: 5000, Currency: "RUB", PaymentProvider: PaymentProviderPlatega,
	}
	require.NoError(t, svc.db.WithContext(ctx).Create(order).Error)

	// Снимок панели ДО оплаты: устаревшее состояние (free, без денег).
	staleSub, err := svc.GetByID(ctx, sub.ID)
	require.NoError(t, err)
	require.Nil(t, staleSub.ProductID)

	now := time.Now().UTC().Truncate(time.Second)

	// Конкурентная оплата подтверждается между «чтением» панели и записью.
	activated, err := svc.ConfirmOrderPaidCAS(ctx, ConfirmPaidOrderParams{OrderID: order.ID, PaidAt: now, ActivatedAt: now, Subscription: staleSub, Product: product, ApplyPlan: nil, CallbackAmountCents: 5000, ProviderPaymentID: "", ProviderFeeCents: nil})
	require.NoError(t, err)
	require.True(t, activated)

	// Панель пишет по своему устаревшему снимку.
	adminExpiry := now.Add(45 * 24 * time.Hour)
	adminWrite, err := svc.UpdateSubscriptionAdminPlan(ctx, UpdateSubscriptionAdminPlanParams{
		SubscriptionID: staleSub.ID,
		PlanID:         paidPlan.ID,
		Status:         string(SubscriptionStatusActive),
		ExpiresAt:      &adminExpiry,
		StartedAt:      staleSub.StartedAt,
		ClearPaidState: false,
	})
	require.NoError(t, err)

	// Admin intent применён к управляющим полям…
	assert.Equal(t, paidPlan.ID, adminWrite.PlanID)
	assert.Equal(t, string(SubscriptionStatusActive), adminWrite.Status)
	require.NotNil(t, adminWrite.ExpiresAt)
	assert.WithinDuration(t, now.Add(45*24*time.Hour), *adminWrite.ExpiresAt, time.Minute)
	assert.Zero(t, adminWrite.RemindersSent)

	// …а money-поля оплаты не затёрты.
	require.NotNil(t, adminWrite.ProductID)
	assert.Equal(t, product.ID, *adminWrite.ProductID)
	assert.Equal(t, int64(5000), adminWrite.PricePaidCents)
	require.NotNil(t, adminWrite.Currency)
	assert.Equal(t, "RUB", *adminWrite.Currency)
}

// TestUpdateSubscriptionAdminPlan_ClearPaidState — free-даунгрейд админом
// сбрасывает деньги/продукт/expiry, но не задевает остальные поля строки.
func TestUpdateSubscriptionAdminPlan_ClearPaidState(t *testing.T) {
	t.Parallel()

	svc := newTestService(t)
	ctx := context.Background()

	plan := &Plan{Name: "plan-admin-clear", DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, svc.db.WithContext(ctx).Create(plan).Error)
	product := &Product{PlanID: plan.ID, Name: "AdminClear 30", DurationDays: 30, PriceCents: 2300, Currency: "RUB", IsActive: true}
	require.NoError(t, svc.db.WithContext(ctx).Create(product).Error)

	currency := "RUB"
	sub := createTestSubscription(t, svc, 9704, "admin-clear", "client-admin-clear")
	sub.PlanID = plan.ID
	sub.ProductID = &product.ID
	sub.PricePaidCents = 2300
	sub.Currency = &currency
	sub.RemindersSent = 3
	require.NoError(t, svc.db.Save(sub).Error)

	updated, err := svc.UpdateSubscriptionAdminPlan(ctx, UpdateSubscriptionAdminPlanParams{
		SubscriptionID: sub.ID,
		PlanID:         plan.ID,
		Status:         string(SubscriptionStatusActive),
		ExpiresAt:      nil,
		StartedAt:      nil,
		ClearPaidState: true,
	})
	require.NoError(t, err)

	assert.Nil(t, updated.ProductID)
	assert.Zero(t, updated.PricePaidCents)
	assert.Nil(t, updated.Currency)
	assert.Nil(t, updated.ExpiresAt)
	assert.Zero(t, updated.RemindersSent)
}

// TestUpdateSubscriptionAdminPlan_MissingRow — несуществующая подписка даёт
// sentinel ErrSubscriptionNotFound, а не сырую gorm-ошибку.
func TestUpdateSubscriptionAdminPlan_MissingRow(t *testing.T) {
	t.Parallel()

	svc := newTestService(t)

	_, err := svc.UpdateSubscriptionAdminPlan(context.Background(), UpdateSubscriptionAdminPlanParams{
		SubscriptionID: 999999,
		PlanID:         1,
		Status:         string(SubscriptionStatusActive),
	})
	require.ErrorIs(t, err, ErrSubscriptionNotFound)
}
