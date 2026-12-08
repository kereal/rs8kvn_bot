package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/kereal/rs8kvn_bot/internal/config"
	"github.com/kereal/rs8kvn_bot/internal/database"
	"github.com/kereal/rs8kvn_bot/internal/service"

	"github.com/stretchr/testify/require"
)

// trafficFixture creates a plan with the given limit, a product and one active
// subscription; it returns a server with a connected traffic service. Nodes
// are not bound: polling 3x-ui does not happen in a unit test, the response
// shape and the boundary states are checked without live panels.
func trafficFixture(t *testing.T, limitBytes int64) (*Server, []*database.Subscription) {
	t.Helper()

	srv, db := newSubscriptionTestServer(t)
	ctx := context.Background()

	plan := &database.Plan{Name: "traffic-plan", IsActive: true, DevicesLimit: 2, TrafficLimit: limitBytes}
	require.NoError(t, db.CreatePlan(ctx, plan))

	product := &database.Product{PlanID: plan.ID, Name: "30 дней", DurationDays: 30, PriceCents: 10000, Currency: "RUB", IsActive: true}
	require.NoError(t, db.GetDB().Create(product).Error)

	sub := &database.Subscription{
		TelegramID: 777000777, Username: "traffic-user", ClientID: "c-777", SubscriptionID: "sub-777",
		Status: "active", PlanID: plan.ID, ProductID: &product.ID,
	}
	require.NoError(t, db.GetDB().Create(sub).Error)

	// The same service as in newSubscriptionTestServer, separately as a
	// TrafficSource.
	srv.SetTrafficSource(service.NewSubscriptionService(db, service.NodeClients{}, nil, &config.Config{}))

	return srv, []*database.Subscription{sub}
}

func TestAPI_SubscriptionTrafficForm(t *testing.T) {
	t.Parallel()

	// A 100 GB limit: no nodes, the read is unavailable, but the response shape
	// is complete.
	srv, _ := trafficFixture(t, 100<<30)

	rec := do(t, srv, http.MethodGet, "/admin/api/subscriptions/1/traffic", testToken, "")
	require.Equal(t, http.StatusOK, rec.Code)

	var payload map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	for _, key := range []string{"used_gb", "limit_gb", "percentage", "unlimited", "available", "reset_info", "plan_name"} {
		require.Contains(t, payload, key)
	}
	require.Equal(t, false, payload["unlimited"])
	require.Equal(t, false, payload["available"])
	require.Equal(t, "30 дней", payload["plan_name"]) // the product overrides the plan name
	require.Equal(t, float64(100), payload["limit_gb"])
}

func TestAPI_SubscriptionTrafficUnlimited(t *testing.T) {
	t.Parallel()

	// A zero limit — unlimited: nodes are not polled, unlimited=true.
	srv, _ := trafficFixture(t, 0)

	rec := do(t, srv, http.MethodGet, "/admin/api/subscriptions/1/traffic", testToken, "")
	require.Equal(t, http.StatusOK, rec.Code)

	var payload map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	require.Equal(t, true, payload["unlimited"])
	require.Equal(t, float64(0), payload["limit_gb"])
}

func TestAPI_SubscriptionTrafficNotFound(t *testing.T) {
	t.Parallel()

	srv, _ := trafficFixture(t, 100<<30)

	rec := do(t, srv, http.MethodGet, "/admin/api/subscriptions/9999/traffic", testToken, "")
	require.Equal(t, http.StatusNotFound, rec.Code)
	require.Contains(t, rec.Body.String(), "not_found")
}

func TestAPI_SubscriptionTrafficNotWired(t *testing.T) {
	t.Parallel()

	// Without SetTrafficSource the endpoint answers 503 instead of crashing.
	srv, _ := newTestServer(t)

	rec := do(t, srv, http.MethodGet, "/admin/api/subscriptions/1/traffic", testToken, "")
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
}
