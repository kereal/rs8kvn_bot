package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kereal/rs8kvn_bot/internal/database"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// revenueRequest serves GET /admin/api/revenue through a local mux with the
// same withAuth as in server.go: the route is registered by the integrator,
// and the test must check the handler and its guards without modifying
// server.go.
func revenueRequest(t *testing.T, srv *Server, token, query string) *httptest.ResponseRecorder {
	t.Helper()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /admin/api/revenue", srv.withAuth(srv.handleRevenue))

	req := httptest.NewRequest(http.MethodGet, "/admin/api/revenue"+query, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	return rec
}

// revenueSeedTelegramID returns a unique telegram_id for each seed:
// subscriptions.telegram_id is a uniqueIndex, and the helper may be called
// several times in one test (mixed currencies).
var revenueSeedTelegramID atomic.Int64

// seedRevenueOrder creates plan -> product -> subscription -> one paid order
// today in the given currency: the minimal set for checking the revenue
// response shape.
func seedRevenueOrder(t *testing.T, db *database.Service, currency string, amountCents int64) {
	t.Helper()
	ctx := context.Background()

	plan := &database.Plan{Name: "rev-plan-" + currency, DevicesLimit: 1, TrafficLimit: 1024}
	require.NoError(t, db.GetDB().Create(plan).Error)

	product := &database.Product{PlanID: plan.ID, Name: "rev-product-" + currency, DurationDays: 30, PriceCents: amountCents, Currency: currency}
	require.NoError(t, db.GetDB().Create(product).Error)

	sub := &database.Subscription{
		TelegramID: revenueSeedTelegramID.Add(1), ClientID: "rev-c1-" + currency, SubscriptionID: "rev-sub-1-" + currency,
		Status: "active", PlanID: plan.ID,
	}
	require.NoError(t, db.CreateSubscription(ctx, sub, ""))

	// The payment is recorded at the current moment: the revenue window covers
	// the last days, so the order stays in the window even if the day changes
	// (00:00 UTC) between creating the order and making the request.
	paidAt := time.Now().UTC()
	require.NoError(t, db.GetDB().Create(&database.Order{
		SubscriptionID: sub.ID, ProductID: product.ID, Status: database.OrderStatusPaid,
		AmountCents: amountCents, Currency: currency, PaidAt: &paidAt,
	}).Error)
}

// TestAPI_Revenue checks the revenue screen: the day window, authorization,
// clamps and the behaviour on a storage failure.
func TestAPI_Revenue(t *testing.T) {
	t.Parallel()

	t.Run("returns zero-filled window with seeded order", func(t *testing.T) {
		t.Parallel()

		srv, db := newTestServer(t)
		seedRevenueOrder(t, db, "RUB", 49900)

		rec := revenueRequest(t, srv, testToken, "?days=5")
		require.Equal(t, http.StatusOK, rec.Code)

		var payload revenueResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))

		require.Len(t, payload.Days, 5)
		// The date of the specific day with an order is not fixed: the handler
		// takes time.Now().UTC() itself. At the 00:00 UTC boundary the order stays
		// inside the multi-day window, but may fall into the previous calendar
		// day. We check the invariant: exactly one day with an order, the other
		// days of the window are zero.
		var paidDays int
		for _, day := range payload.Days {
			if day.Orders != 0 || day.RevenueCents != 0 {
				paidDays++
				assert.Equal(t, int64(1), day.Orders)
				assert.Equal(t, int64(49900), day.RevenueCents)
				continue
			}
			assert.Equal(t, int64(0), day.Orders)
			assert.Equal(t, int64(0), day.RevenueCents)
		}
		assert.Equal(t, 1, paidDays)
		assert.Equal(t, int64(1), payload.Totals.PaidOrders)
		assert.Equal(t, int64(49900), payload.Totals.RevenueCents)
		assert.Equal(t, int64(49900), payload.Totals.AvgCheckCents)
		assert.Equal(t, int64(0), payload.Totals.Canceled)
		assert.Equal(t, int64(0), payload.Totals.Expired)
		assert.Equal(t, "RUB", payload.Currency)
		assert.Equal(t, []string{"RUB"}, payload.Currencies)
	})

	// Mixed RUB+XTR: auto-selection stays on RUB, the amounts and counters are
	// strictly of the selected currency, currencies lists both.
	t.Run("mixed currencies keep amounts in selected currency", func(t *testing.T) {
		t.Parallel()

		srv, db := newTestServer(t)
		seedRevenueOrder(t, db, "RUB", 49900)
		seedRevenueOrder(t, db, "XTR", 199)

		rec := revenueRequest(t, srv, testToken, "?days=5")
		require.Equal(t, http.StatusOK, rec.Code)

		var payload revenueResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
		assert.Equal(t, "RUB", payload.Currency)
		assert.Equal(t, []string{"RUB", "XTR"}, payload.Currencies)
		assert.Equal(t, int64(1), payload.Totals.PaidOrders)
		assert.Equal(t, int64(49900), payload.Totals.RevenueCents)
		assert.Equal(t, int64(49900), payload.Totals.AvgCheckCents)

		rec = revenueRequest(t, srv, testToken, "?days=5&currency=XTR")
		require.Equal(t, http.StatusOK, rec.Code)
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
		assert.Equal(t, "XTR", payload.Currency)
		assert.Equal(t, []string{"RUB", "XTR"}, payload.Currencies)
		assert.Equal(t, int64(1), payload.Totals.PaidOrders)
		assert.Equal(t, int64(199), payload.Totals.RevenueCents)
		assert.Equal(t, int64(199), payload.Totals.AvgCheckCents)
	})

	// The requested currency is absent among the paid ones: zero stats for that
	// currency and the available list of currencies.
	t.Run("missing currency returns empty stats with available list", func(t *testing.T) {
		t.Parallel()

		srv, db := newTestServer(t)
		seedRevenueOrder(t, db, "RUB", 49900)

		rec := revenueRequest(t, srv, testToken, "?days=5&currency=USD")
		require.Equal(t, http.StatusOK, rec.Code)

		var payload revenueResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
		assert.Equal(t, "USD", payload.Currency)
		assert.Equal(t, []string{"RUB"}, payload.Currencies)
		assert.Equal(t, int64(0), payload.Totals.PaidOrders)
		assert.Equal(t, int64(0), payload.Totals.RevenueCents)
		assert.Len(t, payload.Days, 5)
		for _, day := range payload.Days {
			assert.Equal(t, int64(0), day.RevenueCents)
		}
	})

	// Refunds live only in the audit log and enter the totals strictly in their
	// own currency: gross/refund/net are three different numbers of one period.
	t.Run("refunds split gross net and currency", func(t *testing.T) {
		t.Parallel()

		srv, db := newTestServer(t)
		seedRevenueOrder(t, db, "RUB", 49900)

		now := time.Now().UTC()
		require.NoError(t, db.GetDB().Create(&database.AuditLog{
			EntityType: database.EntityOrder, Event: database.AuditEventPaymentRefunded,
			ActorType: database.ActorPaymentProvider, CreatedAt: now,
			Details: `{"amount_cents":49900,"currency":"RUB","downgraded":true}`,
		}).Error)
		require.NoError(t, db.GetDB().Create(&database.AuditLog{
			EntityType: database.EntityOrder, Event: database.AuditEventChargebackReceived,
			ActorType: database.ActorPaymentProvider, CreatedAt: now,
			Details: `{"amount_cents":199,"currency":"XTR","downgraded":false}`,
		}).Error)

		rec := revenueRequest(t, srv, testToken, "?days=5")
		require.Equal(t, http.StatusOK, rec.Code)

		var payload revenueResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
		assert.Equal(t, "RUB", payload.Currency)
		assert.Equal(t, int64(49900), payload.Totals.GrossRevenueCents)
		assert.Equal(t, int64(49900), payload.Totals.RefundedCents)
		assert.Equal(t, int64(0), payload.Totals.NetRevenueCents)
		assert.Equal(t, int64(1), payload.Totals.RefundCount)
		assert.Equal(t, int64(0), payload.Totals.ChargebackCount)

		rec = revenueRequest(t, srv, testToken, "?days=5&currency=XTR")
		require.Equal(t, http.StatusOK, rec.Code)
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
		assert.Equal(t, int64(0), payload.Totals.GrossRevenueCents)
		assert.Equal(t, int64(199), payload.Totals.RefundedCents)
		assert.Equal(t, int64(-199), payload.Totals.NetRevenueCents)
		assert.Equal(t, int64(1), payload.Totals.ChargebackCount)
	})

	t.Run("malformed currency is bad request", func(t *testing.T) {
		t.Parallel()

		srv, _ := newTestServer(t)

		rec := revenueRequest(t, srv, testToken, "?currency=RUBLES")
		assert.Equal(t, http.StatusBadRequest, rec.Code)

		rec = revenueRequest(t, srv, testToken, "?currency=R%20B")
		assert.Equal(t, http.StatusBadRequest, rec.Code)
	})

	t.Run("requires token", func(t *testing.T) {
		t.Parallel()

		srv, _ := newTestServer(t)

		rec := revenueRequest(t, srv, "", "")

		assert.Equal(t, http.StatusUnauthorized, rec.Code)
	})

	t.Run("malformed days is bad request", func(t *testing.T) {
		t.Parallel()

		srv, _ := newTestServer(t)

		rec := revenueRequest(t, srv, testToken, "?days=abc")

		assert.Equal(t, http.StatusBadRequest, rec.Code)
	})

	t.Run("days out of range are clamped", func(t *testing.T) {
		t.Parallel()

		srv, _ := newTestServer(t)

		rec := revenueRequest(t, srv, testToken, "?days=100000")
		require.Equal(t, http.StatusOK, rec.Code)

		var payload revenueResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
		assert.Len(t, payload.Days, 365)
	})

	t.Run("store failure is internal error", func(t *testing.T) {
		t.Parallel()

		srv, db := newTestServer(t)
		require.NoError(t, db.Close())

		rec := revenueRequest(t, srv, testToken, "")

		assert.Equal(t, http.StatusInternalServerError, rec.Code)
	})
}
