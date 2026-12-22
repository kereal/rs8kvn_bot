package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kereal/rs8kvn_bot/internal/database"
	"github.com/kereal/rs8kvn_bot/internal/service"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeDeactivator records the deactivate-blocked call and returns a canned
// result, so HTTP tests verify the panel calls the service instead of
// revoking subscriptions itself (spec 06: the panel never sends messages).
type fakeDeactivator struct {
	calledWith uint
	result     *service.DeactivationResult
	err        error
}

func (f *fakeDeactivator) DeactivateBlockedBroadcastRecipients(_ context.Context, broadcastID uint) (*service.DeactivationResult, error) {
	f.calledWith = broadcastID

	return f.result, f.err
}

// seedBroadcastAudience creates count active free-plan subscriptions so the
// default broadcast filter selects a known audience. The test DSN enforces
// the plans foreign key, so PlanID is set to the seeded free plan.
func seedBroadcastAudience(t *testing.T, db *database.Service, firstID, count int64) {
	t.Helper()

	plan, err := db.GetPlanByName(context.Background(), database.FreePlanName)
	require.NoError(t, err)

	for i := range count {
		sub := &database.Subscription{
			TelegramID:     firstID + i,
			Username:       fmt.Sprintf("user%d", firstID+i),
			ClientID:       fmt.Sprintf("bc-client-%d", firstID+i),
			SubscriptionID: fmt.Sprintf("bc-sub-%d", firstID+i),
			Status:         string(database.SubscriptionStatusActive),
			PlanID:         plan.ID,
		}
		require.NoError(t, db.GetDB().Create(sub).Error)
	}
}

// seedBroadcast inserts a broadcast row with the given status.
func seedBroadcast(t *testing.T, db *database.Service, name, status string) *database.Broadcast {
	t.Helper()

	b := &database.Broadcast{
		Name:        name,
		MessageText: "Текст рассылки",
		Filters:     "{}",
		Status:      status,
	}
	require.NoError(t, db.GetDB().Create(b).Error)

	return b
}

func broadcastPayloadJSON(name, text, filters string, planned string) string {
	plannedPart := "null"
	if planned != "" {
		plannedPart = fmt.Sprintf("%q", planned)
	}

	return fmt.Sprintf(`{"name":%q,"message_text":%q,"filters":%s,"planned_at":%s}`, name, text, filters, plannedPart)
}

// doCreateBroadcast sends POST /admin/api/broadcasts with a valid unique
// Idempotency-Key — after migration 042 the key is mandatory (§4).
func doCreateBroadcast(t *testing.T, srv *Server, key, body string) *httptest.ResponseRecorder {
	t.Helper()

	return doWithHeaders(t, srv, http.MethodPost, "/admin/api/broadcasts", testToken, body,
		map[string]string{"Idempotency-Key": key})
}

func auditRowsByEvent(t *testing.T, db *database.Service, event string) []database.AuditLog {
	t.Helper()

	var rows []database.AuditLog
	require.NoError(t, db.GetDB().Where("event = ?", event).Order("id ASC").Find(&rows).Error)

	return rows
}

func TestAPI_BroadcastsCreate(t *testing.T) {
	t.Parallel()

	srv, db := newTestServer(t)
	seedBroadcastAudience(t, db, 700001, 3)

	body := broadcastPayloadJSON("Чёрная пятница", "Скидки!", "{}", "")
	rec := doCreateBroadcast(t, srv, "create-black-friday", body)
	require.Equal(t, http.StatusCreated, rec.Code)

	var detail map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))

	assert.NotZero(t, detail["id"])
	assert.Equal(t, "Чёрная пятница", detail["name"])
	assert.Equal(t, "scheduled", detail["status"])
	assert.Equal(t, "Скидки!", detail["message_text"])
	// filters is returned as a parsed object, the message text — in full (draft).
	assert.Equal(t, map[string]any{}, detail["filters"])
	assert.NotEmpty(t, detail["filters_text"])
	assert.Contains(t, detail, "errors_preview")
	assert.Contains(t, detail, "snapshot_taken")

	// The full delivery_report is never returned anywhere (§4).
	assert.NotContains(t, rec.Body.String(), "delivery_report")

	// Audit: broadcast_created from an admin, without the full text.
	rows := auditRowsByEvent(t, db, "broadcast_created")
	require.Len(t, rows, 1)
	assert.Equal(t, string(database.EntityBroadcast), string(rows[0].EntityType))
	assert.Equal(t, string(database.ActorAdmin), string(rows[0].ActorType))
	require.NotNil(t, rows[0].NewState)
	assert.NotContains(t, *rows[0].NewState, "Скидки!")
	assert.Contains(t, *rows[0].NewState, "sha256")
}

func TestAPI_BroadcastsCreate_RejectsNonJSONContentType(t *testing.T) {
	t.Parallel()

	srv, _ := newTestServer(t)

	// P4: mutations accept only application/json; a malformed client gets 415
	// instead of a silent success.
	rec := doWithHeaders(t, srv, http.MethodPost, "/admin/api/broadcasts", testToken,
		broadcastPayloadJSON("ct", "Текст", "{}", ""),
		map[string]string{"Content-Type": "text/plain", "Idempotency-Key": "ct-reject"})
	require.Equal(t, http.StatusUnsupportedMediaType, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), "unsupported_media_type")
}

func TestAPI_BroadcastsCreate_PlannedAtNormalizedToUTC(t *testing.T) {
	t.Parallel()

	srv, db := newTestServer(t)
	seedBroadcastAudience(t, db, 710001, 1)

	// P15: time in the API is RFC3339 UTC. The client sends a +03:00 offset — the
	// server stores and returns the same moment in UTC. The planned moment is
	// always built in the future: the handler rejects scheduled broadcasts in
	// the past (broadcasts.go validates planned_at).
	moscow := time.FixedZone("UTC+3", 3*60*60)
	planned := time.Now().UTC().Add(30 * time.Minute).Truncate(time.Minute)
	input := planned.In(moscow).Format(time.RFC3339)
	expected := planned.Format(time.RFC3339)

	rec := doCreateBroadcast(t, srv, "planned-utc",
		broadcastPayloadJSON("utc", "Текст", "{}", input))
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())

	var created map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
	assert.Equal(t, expected, created["planned_at"])
}

func TestAPI_BroadcastsCreate_IdempotencyKey(t *testing.T) {
	t.Parallel()

	t.Run("missing key is rejected", func(t *testing.T) {
		t.Parallel()

		srv, db := newTestServer(t)
		seedBroadcastAudience(t, db, 705001, 1)

		rec := do(t, srv, http.MethodPost, "/admin/api/broadcasts", testToken,
			broadcastPayloadJSON("Без ключа", "Текст", "{}", ""))

		require.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Contains(t, rec.Body.String(), "idempotency")
	})

	t.Run("oversized key is rejected", func(t *testing.T) {
		t.Parallel()

		srv, _ := newTestServer(t)

		rec := doCreateBroadcast(t, srv, strings.Repeat("k", 129),
			broadcastPayloadJSON("Длинный ключ", "Текст", "{}", ""))

		require.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Contains(t, rec.Body.String(), "idempotency")
	})

	t.Run("same request creates one broadcast", func(t *testing.T) {
		t.Parallel()

		srv, db := newTestServer(t)
		seedBroadcastAudience(t, db, 705002, 1)
		body := broadcastPayloadJSON("Один раз", "Текст", "{}", "")
		headers := map[string]string{"Idempotency-Key": "create-once"}

		first := doWithHeaders(t, srv, http.MethodPost, "/admin/api/broadcasts", testToken, body, headers)
		second := doWithHeaders(t, srv, http.MethodPost, "/admin/api/broadcasts", testToken, body, headers)
		require.Equal(t, http.StatusCreated, first.Code, first.Body.String())
		require.Equal(t, http.StatusCreated, second.Code, second.Body.String())

		var firstDetail, secondDetail map[string]any
		require.NoError(t, json.Unmarshal(first.Body.Bytes(), &firstDetail))
		require.NoError(t, json.Unmarshal(second.Body.Bytes(), &secondDetail))
		assert.Equal(t, firstDetail["id"], secondDetail["id"])

		var broadcasts []database.Broadcast
		require.NoError(t, db.GetDB().Find(&broadcasts).Error)
		assert.Len(t, broadcasts, 1)
		assert.Len(t, auditRowsByEvent(t, db, "broadcast_created"), 1)
	})

	t.Run("same key with different payload conflicts", func(t *testing.T) {
		t.Parallel()

		srv, db := newTestServer(t)
		seedBroadcastAudience(t, db, 705003, 1)
		headers := map[string]string{"Idempotency-Key": "changed-payload"}

		first := doWithHeaders(t, srv, http.MethodPost, "/admin/api/broadcasts", testToken,
			broadcastPayloadJSON("Первый", "Текст", "{}", ""), headers)
		second := doWithHeaders(t, srv, http.MethodPost, "/admin/api/broadcasts", testToken,
			broadcastPayloadJSON("Другой", "Текст", "{}", ""), headers)
		require.Equal(t, http.StatusCreated, first.Code, first.Body.String())
		require.Equal(t, http.StatusConflict, second.Code, second.Body.String())

		var broadcasts []database.Broadcast
		require.NoError(t, db.GetDB().Find(&broadcasts).Error)
		assert.Len(t, broadcasts, 1)
	})

	t.Run("replay ignores current audience", func(t *testing.T) {
		t.Parallel()

		srv, db := newTestServer(t)
		seedBroadcastAudience(t, db, 705004, 1)
		body := broadcastPayloadJSON("Аудитория ушла", "Текст", "{}", "")
		headers := map[string]string{"Idempotency-Key": "audience-drift"}

		first := doWithHeaders(t, srv, http.MethodPost, "/admin/api/broadcasts", testToken, body, headers)
		require.Equal(t, http.StatusCreated, first.Code, first.Body.String())

		var created map[string]any
		require.NoError(t, json.Unmarshal(first.Body.Bytes(), &created))

		// The audience emptied after the first creation: the subscription was
		// revoked. A retry of the same payload must return a replay, not a 409
		// audience empty — idempotency does not depend on the current audience.
		require.NoError(t, db.GetDB().Model(&database.Subscription{}).
			Where("telegram_id = ?", int64(705004)).
			Update("status", string(database.SubscriptionStatusRevoked)).Error)

		second := doWithHeaders(t, srv, http.MethodPost, "/admin/api/broadcasts", testToken, body, headers)
		require.Equal(t, http.StatusCreated, second.Code, second.Body.String())

		var replayed map[string]any
		require.NoError(t, json.Unmarshal(second.Body.Bytes(), &replayed))
		assert.Equal(t, created["id"], replayed["id"])

		var broadcasts []database.Broadcast
		require.NoError(t, db.GetDB().Find(&broadcasts).Error)
		assert.Len(t, broadcasts, 1)
		assert.Len(t, auditRowsByEvent(t, db, "broadcast_created"), 1)

		// The conflict also does not depend on the audience: same key, different
		// payload.
		third := doWithHeaders(t, srv, http.MethodPost, "/admin/api/broadcasts", testToken,
			broadcastPayloadJSON("Другой", "Текст", "{}", ""), headers)
		require.Equal(t, http.StatusConflict, third.Code, third.Body.String())
	})
}

func TestAPI_BroadcastsCreate_EmptyAudience(t *testing.T) {
	t.Parallel()

	srv, _ := newTestServer(t)

	rec := doCreateBroadcast(t, srv, "create-empty-audience",
		broadcastPayloadJSON("Пусто", "Текст", "{}", ""))
	require.Equal(t, http.StatusConflict, rec.Code)
	assert.Contains(t, rec.Body.String(), "in_use")

	var payload map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	details, _ := payload["details"].(map[string]any)
	assert.Equal(t, float64(0), details["audience"])
}

func TestAPI_BroadcastsCreate_Validation(t *testing.T) {
	t.Parallel()

	srv, db := newTestServer(t)
	seedBroadcastAudience(t, db, 710001, 1)

	cases := []struct {
		name    string
		body    string
		details string
	}{
		{"empty name", broadcastPayloadJSON("", "Текст", "{}", ""), "name"},
		{"empty text", broadcastPayloadJSON("Название", "", "{}", ""), "message_text"},
		{"unknown plan_type", broadcastPayloadJSON("Название", "Текст", `{"plan_type":"vip"}`, ""), "filters"},
		{"unknown status", broadcastPayloadJSON("Название", "Текст", `{"subscription_status":"expired"}`, ""), "filters"},
		{"planned in past", broadcastPayloadJSON("Название", "Текст", "{}", "2020-01-01T00:00:00Z"), "planned_at"},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rec := doCreateBroadcast(t, srv, fmt.Sprintf("create-validation-%d", i), tc.body)
			require.Equal(t, http.StatusBadRequest, rec.Code)
			assert.Contains(t, rec.Body.String(), "validation")
			assert.Contains(t, rec.Body.String(), tc.details)
		})
	}
}

func TestAPI_BroadcastsCreate_RequiresToken(t *testing.T) {
	t.Parallel()

	srv, _ := newTestServer(t)

	rec := do(t, srv, http.MethodPost, "/admin/api/broadcasts", "",
		broadcastPayloadJSON("Название", "Текст", "{}", ""))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestAPI_BroadcastsUpdate_Draft(t *testing.T) {
	t.Parallel()

	srv, db := newTestServer(t)
	seedBroadcastAudience(t, db, 720001, 2)
	b := seedBroadcast(t, db, "Старое имя", string(database.BroadcastStatusScheduled))

	body := broadcastPayloadJSON("Новое имя", "Новый текст", `{"subscription_status":"all"}`, "")
	rec := do(t, srv, http.MethodPut, fmt.Sprintf("/admin/api/broadcasts/%d", b.ID), testToken, body)
	require.Equal(t, http.StatusOK, rec.Code)

	var detail map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
	assert.Equal(t, "Новое имя", detail["name"])
	assert.Equal(t, "Новый текст", detail["message_text"])
	assert.Equal(t, map[string]any{"subscription_status": "all"}, detail["filters"])

	// Audit: old/new contain only changed fields, the text — a hash.
	rows := auditRowsByEvent(t, db, "broadcast_updated")
	require.Len(t, rows, 1)
	require.NotNil(t, rows[0].OldState)
	require.NotNil(t, rows[0].NewState)
	assert.Contains(t, *rows[0].OldState, "Старое имя")
	assert.Contains(t, *rows[0].NewState, "Новое имя")
	assert.NotContains(t, *rows[0].OldState, "Текст рассылки")
	assert.NotContains(t, *rows[0].NewState, "Новый текст")
	assert.Contains(t, *rows[0].NewState, "sha256")
}

func TestAPI_BroadcastsUpdate_Running(t *testing.T) {
	t.Parallel()

	srv, db := newTestServer(t)
	b := seedBroadcast(t, db, "Идёт", string(database.BroadcastStatusRunning))

	rec := do(t, srv, http.MethodPut, fmt.Sprintf("/admin/api/broadcasts/%d", b.ID), testToken,
		broadcastPayloadJSON("Правка", "Текст", "{}", ""))
	require.Equal(t, http.StatusConflict, rec.Code)
	assert.Contains(t, rec.Body.String(), "in_use")
	assert.Contains(t, rec.Body.String(), "running")
}

func TestAPI_BroadcastsCancel(t *testing.T) {
	t.Parallel()

	srv, db := newTestServer(t)
	b := seedBroadcast(t, db, "Отменяемая", string(database.BroadcastStatusRunning))

	rec := do(t, srv, http.MethodPost, fmt.Sprintf("/admin/api/broadcasts/%d/cancel", b.ID), testToken, "")
	require.Equal(t, http.StatusOK, rec.Code)

	var detail map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
	assert.Equal(t, "canceled", detail["status"])

	// Cancellation audit.
	rows := auditRowsByEvent(t, db, "broadcast_canceled")
	require.Len(t, rows, 1)
	assert.Equal(t, string(database.ActorAdmin), string(rows[0].ActorType))

	// Second cancellation of a completed one — 409 stale.
	rec = do(t, srv, http.MethodPost, fmt.Sprintf("/admin/api/broadcasts/%d/cancel", b.ID), testToken, "")
	require.Equal(t, http.StatusConflict, rec.Code)
	assert.Contains(t, rec.Body.String(), "stale")
}

func TestAPI_BroadcastsRetry(t *testing.T) {
	t.Parallel()

	srv, db := newTestServer(t)
	b := seedBroadcast(t, db, "Провалилась", string(database.BroadcastStatusFailed))
	require.NoError(t, db.GetDB().Model(b).Update("retry_count", 2).Error)

	rec := do(t, srv, http.MethodPost, fmt.Sprintf("/admin/api/broadcasts/%d/retry", b.ID), testToken, "")
	require.Equal(t, http.StatusOK, rec.Code)

	var detail map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
	assert.Equal(t, "scheduled", detail["status"])
	// last_error is preserved: the admin must see the reason for the failure.
	assert.NotEmpty(t, detail["retry_count"])

	rows := auditRowsByEvent(t, db, "broadcast_retried")
	require.Len(t, rows, 1)

	// A repeated retry of an already scheduled broadcast — idempotent 200 without
	// a second audit record: no duplicate delivery or false events (W6).
	rec = do(t, srv, http.MethodPost, fmt.Sprintf("/admin/api/broadcasts/%d/retry", b.ID), testToken, "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
	assert.Equal(t, "scheduled", detail["status"])
	assert.Len(t, auditRowsByEvent(t, db, "broadcast_retried"), 1)

	// A completed broadcast cannot be repeated: 409 stale.
	done := seedBroadcast(t, db, "Завершена", string(database.BroadcastStatusCompleted))
	rec = do(t, srv, http.MethodPost, fmt.Sprintf("/admin/api/broadcasts/%d/retry", done.ID), testToken, "")
	require.Equal(t, http.StatusConflict, rec.Code)
	assert.Contains(t, rec.Body.String(), "stale")
}

func TestAPI_BroadcastsDeactivate_Completed(t *testing.T) {
	t.Parallel()

	srv, db := newTestServer(t)
	fake := &fakeDeactivator{result: &service.DeactivationResult{Targets: 5, Revoked: 4, Failed: 1}}
	srv.SetBroadcastDeactivator(fake)

	b := seedBroadcast(t, db, "Завершённая", string(database.BroadcastStatusCompleted))
	require.NoError(t, db.GetDB().Model(b).Updates(map[string]any{
		"blocked_count": 3, "unreachable_count": 2,
	}).Error)

	rec := do(t, srv, http.MethodPost, fmt.Sprintf("/admin/api/broadcasts/%d/deactivate-blocked", b.ID), testToken, "")
	require.Equal(t, http.StatusOK, rec.Code)

	var payload map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	assert.Equal(t, float64(5), payload["targets"])
	assert.Equal(t, float64(4), payload["revoked"])
	assert.Equal(t, float64(1), payload["failed"])
	assert.Equal(t, float64(b.ID), float64(fake.calledWith), "panel must call the service with the broadcast id")
}

func TestAPI_BroadcastsDeactivate_PartialFailure(t *testing.T) {
	t.Parallel()

	srv, db := newTestServer(t)
	fake := &fakeDeactivator{
		result: &service.DeactivationResult{Targets: 3, Revoked: 2, Failed: 1},
		err:    fmt.Errorf("deprovision subscription 9: panel unreachable"),
	}
	srv.SetBroadcastDeactivator(fake)

	b := seedBroadcast(t, db, "Частичный сбой", string(database.BroadcastStatusFailed))
	require.NoError(t, db.GetDB().Model(b).Update("blocked_count", 3).Error)

	rec := do(t, srv, http.MethodPost, fmt.Sprintf("/admin/api/broadcasts/%d/deactivate-blocked", b.ID), testToken, "")
	require.Equal(t, http.StatusOK, rec.Code)

	var payload map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	assert.Equal(t, float64(2), payload["revoked"])
	assert.Equal(t, float64(1), payload["failed"])
	// A partial failure reaches the panel so the UI shows a warning.
	assert.Contains(t, payload["error"], "panel unreachable")
}

func TestAPI_BroadcastsDeactivate_Guards(t *testing.T) {
	t.Parallel()

	srv, db := newTestServer(t)
	fake := &fakeDeactivator{}
	srv.SetBroadcastDeactivator(fake)

	running := seedBroadcast(t, db, "Идёт", string(database.BroadcastStatusRunning))
	rec := do(t, srv, http.MethodPost, fmt.Sprintf("/admin/api/broadcasts/%d/deactivate-blocked", running.ID), testToken, "")
	require.Equal(t, http.StatusConflict, rec.Code)
	assert.Contains(t, rec.Body.String(), "stale")

	// Completed, but without blocked users — 409 in_use, details.blocked=0.
	done := seedBroadcast(t, db, "Чистая", string(database.BroadcastStatusCompleted))
	rec = do(t, srv, http.MethodPost, fmt.Sprintf("/admin/api/broadcasts/%d/deactivate-blocked", done.ID), testToken, "")
	require.Equal(t, http.StatusConflict, rec.Code)
	assert.Contains(t, rec.Body.String(), "in_use")

	var payload map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	details, _ := payload["details"].(map[string]any)
	assert.Equal(t, float64(0), details["blocked"])
	assert.Zero(t, fake.calledWith, "service must not be called for guarded statuses")
}

func TestAPI_BroadcastsDelete(t *testing.T) {
	t.Parallel()

	srv, db := newTestServer(t)
	running := seedBroadcast(t, db, "Идёт", string(database.BroadcastStatusRunning))
	done := seedBroadcast(t, db, "Завершённая", string(database.BroadcastStatusCompleted))

	// running cannot be deleted.
	rec := do(t, srv, http.MethodDelete, fmt.Sprintf("/admin/api/broadcasts/%d", running.ID), testToken, "")
	require.Equal(t, http.StatusConflict, rec.Code)
	assert.Contains(t, rec.Body.String(), "in_use")

	// Completed one is deleted.
	rec = do(t, srv, http.MethodDelete, fmt.Sprintf("/admin/api/broadcasts/%d", done.ID), testToken, "")
	require.Equal(t, http.StatusOK, rec.Code)

	var payload map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	assert.Equal(t, true, payload["deleted"])

	// Deletion audit.
	rows := auditRowsByEvent(t, db, "broadcast_deleted")
	require.Len(t, rows, 1)

	var count int64
	require.NoError(t, db.GetDB().Model(&database.Broadcast{}).Where("id = ?", done.ID).Count(&count).Error)
	assert.Zero(t, count)
}

func TestAPI_BroadcastsList_NoDeliveryReport(t *testing.T) {
	t.Parallel()

	srv, db := newTestServer(t)
	seedBroadcast(t, db, "Первая", string(database.BroadcastStatusCompleted))
	seedBroadcast(t, db, "Вторая", string(database.BroadcastStatusScheduled))

	rec := do(t, srv, http.MethodGet, "/admin/api/broadcasts", testToken, "")
	require.Equal(t, http.StatusOK, rec.Code)

	var payload struct {
		Items []map[string]any `json:"items"`
		Total int64            `json:"total"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	assert.Equal(t, int64(2), payload.Total)
	require.Len(t, payload.Items, 2)
	// Sorting by id DESC — newest on top.
	assert.Equal(t, "Вторая", payload.Items[0]["name"])

	// The full report and message text do not get into the list.
	assert.NotContains(t, rec.Body.String(), "delivery_report")
	assert.NotContains(t, rec.Body.String(), "message_text")

	// Filter by status.
	rec = do(t, srv, http.MethodGet, "/admin/api/broadcasts?status=scheduled", testToken, "")
	require.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	assert.Equal(t, int64(1), payload.Total)
}

func TestAPI_BroadcastsDetail_ErrorsPreview(t *testing.T) {
	t.Parallel()

	srv, db := newTestServer(t)
	b := seedBroadcast(t, db, "С ошибками", string(database.BroadcastStatusFailed))

	report := map[string]any{
		"delivered": []int64{1, 2},
		"errors":    []map[string]any{},
	}
	for i := range 25 {
		report["errors"] = append(report["errors"].([]map[string]any), map[string]any{
			"telegram_id": 800000 + i,
			"error":       fmt.Sprintf("ошибка %d", i),
		})
	}
	raw, err := json.Marshal(report)
	require.NoError(t, err)
	require.NoError(t, db.GetDB().Model(b).Update("delivery_report", string(raw)).Error)

	rec := do(t, srv, http.MethodGet, fmt.Sprintf("/admin/api/broadcasts/%d", b.ID), testToken, "")
	require.Equal(t, http.StatusOK, rec.Code)

	var detail map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))

	preview, ok := detail["errors_preview"].([]any)
	require.True(t, ok, "errors_preview must be an array")
	assert.Len(t, preview, 20, "preview is capped at 20 entries")
	first, _ := preview[0].(map[string]any)
	assert.Equal(t, float64(800000), first["telegram_id"])
}

// Parsed delivery_report on the card: blocked/unreachable — id lists, errors
// — limited to 20, delivered_count — from the delivered list. The full
// delivery_report is still not exposed (§4).
func TestAPI_BroadcastsDetail_DeliveryReport(t *testing.T) {
	t.Parallel()

	srv, db := newTestServer(t)
	b := seedBroadcast(t, db, "С отчётом", string(database.BroadcastStatusCompleted))

	report := map[string]any{
		"delivered":   []int64{700001, 700002},
		"blocked":     []int64{710001, 710002, 710003},
		"unreachable": []int64{720001},
		"errors":      []map[string]any{},
	}
	for i := range 25 {
		report["errors"] = append(report["errors"].([]map[string]any), map[string]any{
			"telegram_id": 800000 + i,
			"error":       fmt.Sprintf("ошибка %d", i),
		})
	}
	raw, err := json.Marshal(report)
	require.NoError(t, err)
	require.NoError(t, db.GetDB().Model(b).Update("delivery_report", string(raw)).Error)

	rec := do(t, srv, http.MethodGet, fmt.Sprintf("/admin/api/broadcasts/%d", b.ID), testToken, "")
	require.Equal(t, http.StatusOK, rec.Code)

	var detail map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
	assert.NotContains(t, rec.Body.String(), "delivery_report")

	assert.Equal(t, float64(2), detail["delivered_count"])
	blocked, ok := detail["blocked"].([]any)
	require.True(t, ok, "blocked must be an array")
	assert.Equal(t, []any{float64(710001), float64(710002), float64(710003)}, blocked)
	unreachable, ok := detail["unreachable"].([]any)
	require.True(t, ok, "unreachable must be an array")
	assert.Equal(t, []any{float64(720001)}, unreachable)

	errs, ok := detail["errors"].([]any)
	require.True(t, ok, "errors must be an array")
	assert.Len(t, errs, 20, "errors are capped at 20 entries")
	first, _ := errs[0].(map[string]any)
	assert.Equal(t, float64(800000), first["telegram_id"])
	assert.Equal(t, "ошибка 0", first["error"])
}

// Without a report (empty "{}") the parsed lists are empty arrays, not null.
func TestAPI_BroadcastsDetail_DeliveryReportEmpty(t *testing.T) {
	t.Parallel()

	srv, db := newTestServer(t)
	b := seedBroadcast(t, db, "Без отчёта", string(database.BroadcastStatusCompleted))
	require.NoError(t, db.GetDB().Model(b).Update("delivery_report", "{}").Error)

	rec := do(t, srv, http.MethodGet, fmt.Sprintf("/admin/api/broadcasts/%d", b.ID), testToken, "")
	require.Equal(t, http.StatusOK, rec.Code)

	var detail map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
	assert.Equal(t, float64(0), detail["delivered_count"])
	for _, key := range []string{"blocked", "unreachable", "errors"} {
		arr, ok := detail[key].([]any)
		require.True(t, ok, "%s must be an array", key)
		assert.Empty(t, arr)
	}
}

// Detail and list read the "audience snapshot" flag from one source: earlier
// the detail always returned false because the flag was simply never filled.
func TestAPI_BroadcastsDetail_SnapshotTaken(t *testing.T) {
	t.Parallel()

	srv, db := newTestServer(t)
	b := seedBroadcast(t, db, "Снятый снимок", string(database.BroadcastStatusCompleted))
	state := `{"snapshot":true,"recipients":[{"telegram_id":900001,"status":"sent","attempts":1}]}`
	require.NoError(t, db.GetDB().Model(b).Update("recipients_state", state).Error)

	rec := do(t, srv, http.MethodGet, fmt.Sprintf("/admin/api/broadcasts/%d", b.ID), testToken, "")
	require.Equal(t, http.StatusOK, rec.Code)

	var detail map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &detail))
	assert.Equal(t, true, detail["snapshot_taken"])
}

func TestAPI_BroadcastsAudience(t *testing.T) {
	t.Parallel()

	srv, db := newTestServer(t)
	seedBroadcastAudience(t, db, 810001, 2)

	rec := do(t, srv, http.MethodGet, "/admin/api/broadcasts/audience", testToken, "")
	require.Equal(t, http.StatusOK, rec.Code)

	var payload map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &payload))
	assert.Equal(t, float64(2), payload["count"])

	// An invalid filter value — 400, not silent ignoring.
	rec = do(t, srv, http.MethodGet, "/admin/api/broadcasts/audience?plan_type=vip", testToken, "")
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	// Dates only in RFC3339.
	rec = do(t, srv, http.MethodGet, "/admin/api/broadcasts/audience?registered_after=01.11.2026", testToken, "")
	assert.Equal(t, http.StatusBadRequest, rec.Code)
}

func TestAPI_BroadcastsPreview(t *testing.T) {
	t.Parallel()

	srv, db := newTestServer(t)
	seedBroadcastAudience(t, db, 820001, 3)

	body := broadcastPayloadJSON("Чёрная пятница", "*Скидка* 50%! [сайт](https://example.com)", "{}", "")
	rec := do(t, srv, http.MethodPost, "/admin/api/broadcasts/preview", testToken, body)
	require.Equal(t, http.StatusOK, rec.Code)

	var preview struct {
		AudienceCount int64   `json:"audience_count"`
		FiltersText   string  `json:"filters_text"`
		PlannedAt     *string `json:"planned_at"`
		MessageRuns   []struct {
			Type string `json:"type"`
			Text string `json:"text"`
			URL  string `json:"url"`
			Bold bool   `json:"bold"`
			Code bool   `json:"code"`
		} `json:"message_runs"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &preview))

	assert.Equal(t, int64(3), preview.AudienceCount)
	assert.Equal(t, "Все активные пользователи", preview.FiltersText)
	assert.Nil(t, preview.PlannedAt)
	require.Len(t, preview.MessageRuns, 3)
	assert.Equal(t, "Скидка", preview.MessageRuns[0].Text)
	assert.True(t, preview.MessageRuns[0].Bold)
	assert.Equal(t, " 50%! ", preview.MessageRuns[1].Text)
	assert.Equal(t, "сайт", preview.MessageRuns[2].Text)
	assert.Equal(t, "https://example.com", preview.MessageRuns[2].URL)

	// The preview creates nothing: the table is still empty.
	var count int64
	require.NoError(t, db.GetDB().Model(&database.Broadcast{}).Count(&count).Error)
	assert.Equal(t, int64(0), count)
}

func TestAPI_BroadcastsPreview_Guards(t *testing.T) {
	t.Parallel()

	srv, db := newTestServer(t)
	seedBroadcastAudience(t, db, 830001, 1)

	// An empty audience is not a preview error: the count is shown, the send is
	// blocked in the interface.
	body := broadcastPayloadJSON("Пусто", "Текст", `{"plan_type":"paid"}`, "")
	rec := do(t, srv, http.MethodPost, "/admin/api/broadcasts/preview", testToken, body)
	require.Equal(t, http.StatusOK, rec.Code)

	var preview struct {
		AudienceCount int64 `json:"audience_count"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &preview))
	assert.Equal(t, int64(0), preview.AudienceCount)

	// An invalid draft is rejected with the same code as on creation.
	rec = do(t, srv, http.MethodPost, "/admin/api/broadcasts/preview", testToken,
		broadcastPayloadJSON("", "Текст", "{}", ""))
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	// An unknown filter value — 400, not silent ignoring.
	rec = do(t, srv, http.MethodPost, "/admin/api/broadcasts/preview", testToken,
		broadcastPayloadJSON("Название", "Текст", `{"plan_type":"vip"}`, ""))
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	// Without a token — 401.
	rec = do(t, srv, http.MethodPost, "/admin/api/broadcasts/preview", "",
		broadcastPayloadJSON("Название", "Текст", "{}", ""))
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestAPI_Broadcasts_NotFound(t *testing.T) {
	t.Parallel()

	srv, _ := newTestServer(t)

	cases := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/admin/api/broadcasts/9999"},
		{http.MethodPut, "/admin/api/broadcasts/9999"},
		{http.MethodDelete, "/admin/api/broadcasts/9999"},
		{http.MethodPost, "/admin/api/broadcasts/9999/cancel"},
		{http.MethodPost, "/admin/api/broadcasts/9999/retry"},
		{http.MethodPost, "/admin/api/broadcasts/9999/deactivate-blocked"},
	}

	for _, tc := range cases {
		rec := do(t, srv, tc.method, tc.path, testToken, "")
		assert.Equal(t, http.StatusNotFound, rec.Code, tc.path)
	}
}
