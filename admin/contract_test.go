package admin

// Contract tests of the panel API: every handler must return exactly the set
// of JSON keys read by the corresponding view. The panel replies success=true
// even to garbage, so a silent field rename or an unfilled snapshot surfaces
// only in the browser; here any key change requires a deliberate update of
// the expectations in this file. Expectations are written by hand from the
// json tags of the DTOs in admin/*.go and are never derived from the runtime.
//
// Source of the bugs this file catches: snapshot_taken was never filled (always
// false), and the plan form sent a number where the view calls .trim().

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/kereal/rs8kvn_bot/internal/database"
	"github.com/kereal/rs8kvn_bot/internal/service"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// contractFixtureID is an explicit id for all fixtures of one test. Ids in
// different tables are independent, and the seeded plans occupy ids 1 and 2.
const contractFixtureID = 301

// contractRow decodes the response body. For lists it takes the first items
// element, for details — the object itself: the key set of one row is the
// contract of the view.
func contractRow(t *testing.T, body []byte) map[string]any {
	t.Helper()

	var payload map[string]any
	require.NoError(t, json.Unmarshal(body, &payload))

	if items, ok := payload["items"].([]any); ok {
		require.NotEmpty(t, items, "list response must contain at least one item")
		row, ok := items[0].(map[string]any)
		require.True(t, ok, "list items must be JSON objects")

		return row
	}

	return payload
}

// contractKeys returns the sorted key set of one row.
func contractKeys(row map[string]any) []string {
	keys := make([]string, 0, len(row))
	for k := range row {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	return keys
}

// contractSeedFixtures seeds one row of every entity via SQL: plan -> node ->
// product -> invite -> subscription -> order -> broadcast -> audit. The test
// DSN enables foreign key checks, so the order matters.
func contractSeedFixtures(t *testing.T, db *database.Service) {
	t.Helper()

	now := time.Now().UTC()
	in30d := now.Add(30 * 24 * time.Hour)
	id := contractFixtureID

	exec := func(query string, args ...any) {
		t.Helper()
		require.NoError(t, db.GetDB().Exec(query, args...).Error)
	}

	exec(`INSERT INTO plans (id, name, is_active, devices_limit, traffic_limit)
		VALUES (?, 'contract-plan', 1, 3, 1073741824)`, id)
	exec(`INSERT INTO nodes (id, name, type, host, subscription_url, inbound_ids, is_active)
		VALUES (?, 'contract-node', '3x-ui', 'http://127.0.0.1:2053', 'https://contract.example/sub', '[1]', 1)`, id)
	exec(`INSERT INTO products (id, plan_id, name, duration_days, price_cents, currency, is_active)
		VALUES (?, ?, 'contract-product', 30, 39900, 'RUB', 1)`, id, id)
	exec(`INSERT INTO invites (code, referrer_tg_id) VALUES ('CTR301', 501000301)`)
	exec(`INSERT INTO subscriptions (id, telegram_id, username, client_id, subscription_id, status,
		plan_id, product_id, price_paid_cents, currency, expires_at, devices, ips)
		VALUES (?, 502000301, 'contract-user', 'contract-client-301', 'contract-sub-301', 'active',
		?, ?, 39900, 'RUB', ?, '[]', '[]')`, id, id, id, in30d)
	exec(`INSERT INTO orders (id, subscription_id, product_id, status, amount_cents, currency,
		payment_provider, provider_payment_id, created_at, expires_at)
		VALUES (?, ?, ?, 'paid', 39900, 'RUB', 'contract-provider', 'contract-payment-301', ?, ?)`,
		id, id, id, now, in30d)
	exec(`INSERT INTO broadcasts (id, name, filters, message_text, status, created_at, updated_at)
		VALUES (?, 'contract-broadcast', '{}', 'текст рассылки', 'completed', ?, ?)`, id, now, now)
	exec(`INSERT INTO audit_log (id, entity_type, entity_id, event, actor_type, details, new_state, created_at)
		VALUES (?, 'subscription', ?, 'subscription_created', 'admin', '{}', '{}', ?)`, id, id, now)
}

// contractSyncStub is a minimal stand-in for the subscription services: the
// panel does not touch the real service, sync answers exactly as programmed
// by the test.
type contractSyncStub struct {
	syncErr error
}

func (s *contractSyncStub) AdminSetPlan(context.Context, uint, uint, int) (*database.Subscription, error) {
	return nil, nil
}

func (s *contractSyncStub) RevokeSubscription(context.Context, uint) (*database.Subscription, error) {
	return nil, nil
}

func (s *contractSyncStub) DeleteByID(context.Context, uint) (*database.Subscription, error) {
	return nil, nil
}

func (s *contractSyncStub) ResetSubscriptionTraffic(context.Context, uint) (service.TrafficResetResult, error) {
	return service.TrafficResetResult{}, nil
}

func (s *contractSyncStub) SyncSubscription(context.Context, uint) error {
	return s.syncErr
}

func TestAPI_Contract_KeySets(t *testing.T) {
	t.Parallel()

	srv, db := newTestServer(t)
	contractSeedFixtures(t, db)

	// Subscription services are needed for detail and sync: without
	// SetSubscriptionServices the mutating endpoints answer 503, and detail
	// cannot be assembled at all. A real database is passed for reads — detail
	// is built from actual rows.
	stub := &contractSyncStub{}
	srv.SetSubscriptionServices(db, stub, stub)

	id := contractFixtureID

	cases := []struct {
		name     string
		method   string
		path     string
		body     string
		expected []string
	}{
		{
			name:     "session",
			method:   http.MethodGet,
			path:     "/admin/api/session",
			expected: []string{"ok"},
		},
		// admin/src/views/Plans.svelte
		{
			name:   "plans list",
			method: http.MethodGet,
			path:   "/admin/api/plans",
			expected: []string{
				"created_at", "devices_limit", "id", "is_active", "name",
				"products_count", "subscriptions_count", "traffic_limit", "updated_at",
			},
		},
		// admin/src/views/Nodes.svelte
		{
			name:   "nodes list",
			method: http.MethodGet,
			path:   "/admin/api/nodes",
			expected: []string{
				"created_at", "has_api_token", "host", "id", "inbound_ids",
				"is_active", "name", "plans_count", "subscription_url",
				"subscriptions_count", "type", "updated_at",
			},
		},
		// admin/src/views/Products.svelte
		{
			name:   "products list",
			method: http.MethodGet,
			path:   "/admin/api/products",
			expected: []string{
				"created_at", "currency", "duration_days", "id", "is_active", "name",
				"orders_count", "plan_id", "plan_name", "price_cents",
				"subscriptions_count", "updated_at",
			},
		},
		// admin/src/views/Invites.svelte
		{
			name:   "invites list",
			method: http.MethodGet,
			path:   "/admin/api/invites",
			expected: []string{
				"code", "created_at", "referred_count", "referrer_tg_id", "subscriptions_count",
			},
		},
		// admin/src/views/Orders.svelte
		{
			name:   "orders list",
			method: http.MethodGet,
			path:   "/admin/api/orders",
			expected: []string{
				"activated_at", "amount_cents", "callback_amount_cents", "created_at",
				"currency", "duration_days", "id", "paid_at",
				"payment_creation_uncertain", "payment_provider", "plan_name",
				"product_name", "provider_fee_cents", "provider_payment_id", "status",
				"subscription_id", "telegram_id",
			},
		},
		// admin/src/views/OrdersDetail.svelte
		{
			name:   "orders detail",
			method: http.MethodGet,
			path:   fmt.Sprintf("/admin/api/orders/%d", id),
			expected: []string{
				"activated_at", "amount_cents", "callback_amount_cents", "created_at",
				"currency", "duration_days", "expires_at", "id", "paid_at",
				"payment_creation_uncertain", "payment_expires_at", "payment_provider",
				"payment_url", "plan_name", "product_id", "product_name",
				"provider_fee_cents", "provider_payment_id", "refunds", "status",
				"subscription_id", "telegram_id",
			},
		},
		// admin/src/views/Broadcasts.svelte
		{
			name:   "broadcasts list",
			method: http.MethodGet,
			path:   "/admin/api/broadcasts",
			expected: []string{
				"blocked_count", "created_at", "failed_count", "finished_at", "id",
				"last_error", "name", "planned_at", "recipients_total", "retry_at",
				"sent_count", "started_at", "status", "unreachable_count",
			},
		},
		// admin/src/views/BroadcastDetail.svelte — snapshot_taken must be
		// present even when it is false: its absence breaks the badge.
		{
			name:   "broadcasts detail",
			method: http.MethodGet,
			path:   fmt.Sprintf("/admin/api/broadcasts/%d", id),
			expected: []string{
				"blocked", "blocked_count", "created_at", "delivered_count",
				"errors", "errors_preview", "failed_count", "filters",
				"filters_text", "finished_at", "id", "last_error",
				"message_text", "name", "planned_at", "recipients_total", "retry_at",
				"retry_count", "sent_count", "snapshot_taken", "started_at", "status",
				"unreachable", "unreachable_count",
			},
		},
		// admin/src/views/AuditLog.svelte
		{
			name:   "audit list",
			method: http.MethodGet,
			path:   "/admin/api/audit",
			expected: []string{
				"actor_id", "actor_type", "created_at", "details", "entity_id",
				"entity_type", "event", "id",
			},
		},
		// admin/src/views/Broadcasts.svelte — preview before sending.
		{
			name:   "broadcasts preview",
			method: http.MethodPost,
			path:   "/admin/api/broadcasts/preview",
			body:   `{"name":"Превью","message_text":"*текст*","filters":{},"planned_at":null}`,
			expected: []string{
				"audience_count", "filters_text", "message_runs", "planned_at",
			},
		},
		// admin/src/views/AuditLog.svelte (row expansion)
		{
			name:   "audit detail",
			method: http.MethodGet,
			path:   fmt.Sprintf("/admin/api/audit/%d", id),
			expected: []string{
				"actor_id", "actor_type", "created_at", "details", "entity_id",
				"entity_type", "event", "id", "new_state", "old_state",
			},
		},
		// admin/src/views/SubscriptionDetail.svelte
		{
			name:   "subscriptions detail",
			method: http.MethodGet,
			path:   fmt.Sprintf("/admin/api/subscriptions/%d", id),
			expected: []string{
				"created_at", "currency", "devices", "duration_days", "expires_at",
				"id", "invite_code", "ips", "last_request", "nodes", "nodes_active",
				"nodes_total", "plan_id", "plan_name", "price_paid_cents",
				"product_id", "referred_by", "reminders_sent", "started_at",
				"status", "sub_url", "subscription_id", "telegram_id",
				"traffic_reminders_sent", "updated_at", "username",
			},
		},
		// admin/src/views/Overview.svelte — top level; nested blocks are
		// checked by a separate subtest below.
		{
			name:   "overview",
			method: http.MethodGet,
			path:   "/admin/api/overview",
			expected: []string{
				"audit", "bindings", "broadcasts", "build", "database",
				"expiring", "last_sub_request", "nodes", "orders",
				"subscriptions",
			},
		},
		{
			name:     "revenue",
			method:   http.MethodGet,
			path:     "/admin/api/revenue?days=7",
			expected: []string{"currencies", "currency", "days", "totals"},
		},
		// admin/src/views/Overview.svelte, Products.svelte — payment mode.
		{
			name:     "payment config",
			method:   http.MethodGet,
			path:     "/admin/api/payment/config",
			expected: []string{"enabled", "provider", "supported_currencies"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rec := do(t, srv, tc.method, tc.path, testToken, tc.body)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

			assert.Equal(t, tc.expected, contractKeys(contractRow(t, rec.Body.Bytes())))
		})
	}

	// admin/src/views/Broadcasts.svelte — keys of every message fragment.
	t.Run("broadcast preview runs", func(t *testing.T) {
		t.Parallel()

		rec := do(t, srv, http.MethodPost, "/admin/api/broadcasts/preview", testToken,
			`{"name":"Превью","message_text":"*текст*","filters":{},"planned_at":null}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		payload := contractRow(t, rec.Body.Bytes())

		runs, ok := payload["message_runs"].([]any)
		require.True(t, ok, "message_runs must be a JSON array")
		require.NotEmpty(t, runs)

		run, ok := runs[0].(map[string]any)
		require.True(t, ok, "message run must be a JSON object")
		assert.Equal(t,
			[]string{"bold", "code", "italic", "strike", "text", "type", "url"},
			contractKeys(run),
		)
	})

	// admin/src/views/Overview.svelte — keys of every nested block.
	t.Run("overview blocks", func(t *testing.T) {
		t.Parallel()

		rec := do(t, srv, http.MethodGet, "/admin/api/overview", testToken, "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		payload := contractRow(t, rec.Body.Bytes())

		blocks := map[string][]string{
			"build":         {"build_time", "commit", "uptime_seconds", "version"},
			"expiring":      {"days", "total"},
			"database":      {"path", "size_bytes"},
			"subscriptions": {"by_status", "total"},
			"nodes":         {"total"},
			"bindings":      {"by_status", "oldest_pending_at", "pending_total"},
			"orders":        {"by_status", "total", "uncertain"},
			"broadcasts":    {"by_status", "total"},
			"audit":         {"events_24h"},
		}

		names := make([]string, 0, len(blocks))
		for name := range blocks {
			names = append(names, name)
		}
		sort.Strings(names)

		for _, name := range names {
			block, ok := payload[name].(map[string]any)
			require.True(t, ok, "overview block %q must be a JSON object", name)
			assert.Equal(t, blocks[name], contractKeys(block), "block %q", name)
		}
	})

	// admin/src/views/Overview.svelte — revenue card: nested blocks
	// days[i] and totals.
	t.Run("revenue blocks", func(t *testing.T) {
		t.Parallel()

		rec := do(t, srv, http.MethodGet, "/admin/api/revenue?days=7", testToken, "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		payload := contractRow(t, rec.Body.Bytes())
		assert.Equal(t, []string{"date", "orders", "revenue_cents"}, contractKeys(payload["days"].([]any)[0].(map[string]any)))
		assert.Len(t, payload["days"], 7)
		assert.Equal(t,
			[]string{
				"avg_check_cents", "canceled", "chargeback_count", "expired",
				"gross_revenue_cents", "net_revenue_cents", "paid_orders",
				"refund_count", "refunded_cents", "revenue_cents",
			},
			contractKeys(payload["totals"].(map[string]any)),
		)
	})

	// admin/src/views/SubscriptionDetail.svelte — POST sync. warning is not part
	// of the permanent set: the key appears only on a partial failure (omitempty),
	// so both branches are checked separately.
	t.Run("sync warning absent on success", func(t *testing.T) {
		t.Parallel()

		rec := do(t, srv, http.MethodPost, fmt.Sprintf("/admin/api/subscriptions/%d/sync", id), testToken, "{}")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		row := contractRow(t, rec.Body.Bytes())
		assert.Equal(t, []string{"subscription"}, contractKeys(row))
		assert.NotContains(t, row, "warning")
	})

	t.Run("sync warning present on partial failure", func(t *testing.T) {
		srvFail, dbFail := newTestServer(t)
		contractSeedFixtures(t, dbFail)

		failing := &contractSyncStub{syncErr: errors.New("node unreachable")}
		srvFail.SetSubscriptionServices(dbFail, failing, failing)

		rec := do(t, srvFail, http.MethodPost,
			fmt.Sprintf("/admin/api/subscriptions/%d/sync", contractFixtureID), testToken, "{}")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

		row := contractRow(t, rec.Body.Bytes())
		assert.Equal(t, []string{"subscription", "warning"}, contractKeys(row))
		assert.NotEmpty(t, row["warning"], "warning must carry a non-empty message")
	})
}

// TestAPI_RouteRegistry pins the full panel route list (ADR-0002, P22): a route
// removed or renamed by accident must fail here, not surface as a dead link in
// the UI. Registration is proven by the mux behaviour: an unregistered path
// falls through to Go's plain-text "404 page not found", while any registered
// route answers with a JSON body (200, 400/404 from the handler, whatever).
// adminAPIRoutes is a method + representative path for every /admin/api/*
// route (dynamic segments — a concrete id). One list feeds both the
// registration and the token checks: a new route cannot appear without both.
var adminAPIRoutes = []string{
	"GET /admin/api/session",
	"GET /admin/api/overview",
	"GET /admin/api/plans",
	"POST /admin/api/plans",
	"PUT /admin/api/plans/1",
	"DELETE /admin/api/plans/1",
	"GET /admin/api/plans/1/nodes",
	"PUT /admin/api/plans/1/nodes",
	"GET /admin/api/nodes",
	"POST /admin/api/nodes",
	"PUT /admin/api/nodes/1",
	"DELETE /admin/api/nodes/1",
	"POST /admin/api/nodes/1/health",
	"POST /admin/api/nodes/health/check",
	"GET /admin/api/nodes/health",
	"GET /admin/api/nodes/1/live",
	"GET /admin/api/products",
	"POST /admin/api/products",
	"PUT /admin/api/products/1",
	"DELETE /admin/api/products/1",
	"GET /admin/api/orders",
	"GET /admin/api/orders/1",
	"GET /admin/api/revenue",
	"GET /admin/api/payment/config",
	"GET /admin/api/sync-queue",
	"GET /admin/api/broadcasts",
	"POST /admin/api/broadcasts",
	"GET /admin/api/broadcasts/audience",
	"POST /admin/api/broadcasts/preview",
	"GET /admin/api/broadcasts/1",
	"PUT /admin/api/broadcasts/1",
	"DELETE /admin/api/broadcasts/1",
	"POST /admin/api/broadcasts/1/cancel",
	"POST /admin/api/broadcasts/1/retry",
	"POST /admin/api/broadcasts/1/deactivate-blocked",
	"GET /admin/api/invites",
	"POST /admin/api/invites",
	"DELETE /admin/api/invites/somecode",
	"GET /admin/api/audit",
	"GET /admin/api/audit/events",
	"GET /admin/api/audit/1",
	"GET /admin/api/trials",
	"GET /admin/api/trials/stats",
	"GET /admin/api/subscriptions",
	"GET /admin/api/subscriptions/1",
	"GET /admin/api/subscriptions/1/traffic",
	"POST /admin/api/subscriptions/1/plan",
	"POST /admin/api/subscriptions/1/revoke",
	"POST /admin/api/subscriptions/1/reset-traffic",
	"POST /admin/api/subscriptions/1/sync",
	"DELETE /admin/api/subscriptions/1",
}

func TestAPI_RouteRegistry(t *testing.T) {
	t.Parallel()

	srv, _ := newTestServer(t)

	for _, route := range adminAPIRoutes {
		t.Run(route, func(t *testing.T) {
			t.Parallel()

			method, path, _ := strings.Cut(route, " ")
			rec := do(t, srv, method, path, testToken, "{}")
			// JSON, not HTML: an unregistered /admin/api/* falls into the SPA
			// fallback "/admin/" and returns 200 with index.html — a body that is
			// "not 404" did not yet prove route registration.
			assert.Contains(t, rec.Header().Get("Content-Type"), "application/json",
				"route %q is not registered in Handler() (SPA fallback served)", route)
		})
	}

	// The SPA fallback lives on "/admin/": the root returns markup, not 404 and
	// not 401.
	rec := do(t, srv, http.MethodGet, "/admin/", testToken, "")
	assert.NotEqual(t, "404 page not found\n", rec.Body.String())
}

// W8: every route in the registry must require a bearer token. A separate
// parameterization, so that a new screen cannot appear without a 401 check.
func TestAPI_RouteRegistryRequiresToken(t *testing.T) {
	t.Parallel()

	srv, _ := newTestServer(t)
	// We check the route guard, not the rate-limiter budget. The budget is
	// consumed once BEFORE the parallel subtests: the shared Server is only
	// read, and failedAuthLimiter itself is thread-safe.
	unlimitedAuthBudget(srv)

	for _, route := range adminAPIRoutes {
		t.Run(route, func(t *testing.T) {
			t.Parallel()

			method, path, _ := strings.Cut(route, " ")
			rec := do(t, srv, method, path, "", "{}")
			assert.Equal(t, http.StatusUnauthorized, rec.Code, "%s %s must require a token", method, path)
		})
	}
}

// W8: API responses are not cached (ADR-0002 P6).
func TestAPI_ResponsesAreNotCached(t *testing.T) {
	t.Parallel()

	srv, _ := newTestServer(t)

	for _, path := range []string{"/admin/api/session", "/admin/api/plans", "/admin/api/overview"} {
		rec := do(t, srv, http.MethodGet, path, testToken, "")
		require.Equal(t, http.StatusOK, rec.Code, path)
		assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"), path)
	}
}
