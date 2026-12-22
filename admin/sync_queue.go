package admin

import (
	"context"
	"net/http"
	"time"

	"github.com/kereal/rs8kvn_bot/internal/database"
)

// SyncQueueStore is the narrow read contract of the sync queue screen. The
// concrete *database.Service satisfies it; the screen never writes anywhere.
type SyncQueueStore interface {
	ListSyncQueue(ctx context.Context, f database.SyncQueueFilter) ([]database.SyncQueueRow, int64, error)
}

const (
	syncQueueDefaultLimit = 50
	syncQueueMaxLimit     = 200
	// syncQueueLastErrorLimit limits last_error in the response: it is free-form
	// text from an external API, not a field for an endless dump.
	syncQueueLastErrorLimit = 300
)

var (
	// syncQueueSortColumns whitelists sortable columns (P8); values are column
	// names of subscription_nodes, never interpolated from the caller.
	syncQueueSortColumns = map[string]bool{
		"updated_at":      true,
		"retry_at":        true,
		"subscription_id": true,
	}

	// syncQueueFilterStatuses are the allowed values of ?status=. active is not
	// part of the queue by definition, so it never appears as a filter either.
	syncQueueFilterStatuses = map[string]bool{
		string(database.SyncStatusPendingAdd):    true,
		string(database.SyncStatusPendingUpdate): true,
		string(database.SyncStatusPendingRemove): true,
	}
)

// syncQueueItem is the DTO of one queued subscription↔node pair. Sync is
// triggered by the existing POST /admin/api/subscriptions/{id}/sync — the row
// only carries the id the UI links to.
type syncQueueItem struct {
	SubscriptionID       uint       `json:"subscription_id"`
	TelegramID           int64      `json:"telegram_id"`
	SubscriptionIDPublic string     `json:"subscription_id_public"`
	NodeID               uint       `json:"node_id"`
	NodeName             string     `json:"node_name"`
	Status               string     `json:"status"`
	RetryCount           int        `json:"retry_count"`
	RetryAt              *time.Time `json:"retry_at"`
	LastError            *string    `json:"last_error"`
	UpdatedAt            time.Time  `json:"updated_at"`
}

func (s *Server) handleListSyncQueue(w http.ResponseWriter, r *http.Request) {
	shared, ok := parseListParams(w, r, syncQueueDefaultLimit, syncQueueMaxLimit, syncQueueSortColumns)
	if !ok {
		return
	}

	f := database.SyncQueueFilter{
		Limit:  shared.Limit,
		Offset: shared.Offset,
		Sort:   shared.Sort,
		Desc:   shared.Desc,
	}

	// The queue is sorted by row age: without an explicit order the oldest rows
	// come first (P8 applies only to the passed parameters).
	if r.URL.Query().Get("order") == "" {
		f.Desc = false
	}

	if raw := r.URL.Query().Get("status"); raw != "" {
		if !syncQueueFilterStatuses[raw] {
			writeError(w, http.StatusBadRequest, "bad_request", "unknown status")
			return
		}
		f.Status = raw
	}

	rows, total, err := s.syncQueue.ListSyncQueue(r.Context(), f)
	if err != nil {
		s.writeStoreError(w, "list sync queue", err)
		return
	}

	items := make([]syncQueueItem, 0, len(rows))
	for _, row := range rows {
		items = append(items, syncQueueItem{
			SubscriptionID:       row.SubscriptionID,
			TelegramID:           row.TelegramID,
			SubscriptionIDPublic: row.SubscriptionIDPublic,
			NodeID:               row.NodeID,
			NodeName:             row.NodeName,
			Status:               row.Status,
			RetryCount:           row.RetryCount,
			RetryAt:              row.RetryAt,
			LastError:            truncateLastError(row.LastError),
			UpdatedAt:            row.UpdatedAt,
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": total})
}

// truncateLastError limits the free-form node error text. An empty string is
// normalized to null — the UI shows a dash.
func truncateLastError(err *string) *string {
	if err == nil {
		return nil
	}

	runes := []rune(*err)
	if len(runes) > syncQueueLastErrorLimit {
		cut := string(runes[:syncQueueLastErrorLimit]) + "…"
		return &cut
	}

	if len(runes) == 0 {
		return nil
	}

	return err
}
