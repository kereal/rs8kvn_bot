package database

import (
	"context"
	"fmt"
	"time"

	"gorm.io/gorm"
)

// SyncQueueFilter — filters for the "Sync queue" screen. Zero value = all
// unsynchronized bindings. String field validation lives in the handler
// (whitelist); here there is only SQL.
type SyncQueueFilter struct {
	Status string // "" | pending_add | pending_update | pending_remove
	Sort   string // updated_at | retry_at | subscription_id
	Desc   bool
	Limit  int
	Offset int
}

// SyncQueueRow — one row of the queue: a specific subscription↔node pair
// that the background worker has not confirmed yet. It is read by a single
// SELECT with JOINs, no N+1; last_error is truncated in the handler.
type SyncQueueRow struct {
	SubscriptionID       uint       `gorm:"column:subscription_id"`
	TelegramID           int64      `gorm:"column:telegram_id"`
	SubscriptionIDPublic string     `gorm:"column:subscription_id_public"`
	NodeID               uint       `gorm:"column:node_id"`
	NodeName             string     `gorm:"column:node_name"`
	Status               string     `gorm:"column:status"`
	RetryCount           int        `gorm:"column:retry_count"`
	RetryAt              *time.Time `gorm:"column:retry_at"`
	LastError            *string    `gorm:"column:last_error"`
	UpdatedAt            time.Time  `gorm:"column:updated_at"`
}

// syncQueueStatuses — the statuses that make up the queue. active is not
// among them: that is an already applied binding.
var syncQueueStatuses = []SyncStatus{
	SyncStatusPendingAdd,
	SyncStatusPendingUpdate,
	SyncStatusPendingRemove,
}

// buildSyncQueueQuery returns a fresh chain with the shared WHERE and
// JOINs. It is used for both COUNT and SELECT: the filters of total and
// items cannot diverge. Sorting and pagination are applied by the caller.
func buildSyncQueueQuery(s *Service, ctx context.Context, f SyncQueueFilter) *gorm.DB {
	q := s.db.WithContext(ctx).Model(&SubscriptionNode{}).
		Joins("JOIN subscriptions ON subscriptions.id = subscription_nodes.subscription_id").
		Joins("LEFT JOIN nodes ON nodes.id = subscription_nodes.node_id")

	if f.Status != "" {
		q = q.Where("subscription_nodes.status = ?", f.Status)
	} else {
		q = q.Where("subscription_nodes.status IN ?", syncQueueStatuses)
	}

	return q
}

// ListSyncQueue returns a page of the queue and the total row count for
// the same filters. By default rows come from the oldest record: age is the
// main signal of a stuck synchronization.
func (s *Service) ListSyncQueue(ctx context.Context, f SyncQueueFilter) (items []SyncQueueRow, total int64, err error) {
	err = buildSyncQueueQuery(s, ctx, f).Count(&total).Error
	if err != nil {
		return nil, 0, fmt.Errorf("failed to count sync queue: %w", err)
	}

	sort := f.Sort
	if sort == "" {
		sort = "updated_at"
	}
	dir := "ASC"
	if f.Desc {
		dir = "DESC"
	}

	err = buildSyncQueueQuery(s, ctx, f).
		Select(`subscription_nodes.subscription_id,
			subscriptions.telegram_id,
			subscriptions.subscription_id AS subscription_id_public,
			subscription_nodes.node_id,
			COALESCE(nodes.name, '') AS node_name,
			subscription_nodes.status,
			subscription_nodes.retry_count,
			subscription_nodes.retry_at,
			subscription_nodes.last_error,
			subscription_nodes.updated_at`).
		Order("subscription_nodes." + sort + " " + dir).
		Order("subscription_nodes.subscription_id ASC").
		Order("subscription_nodes.node_id ASC").
		Limit(f.Limit).
		Offset(f.Offset).
		Scan(&items).Error
	if err != nil {
		return nil, 0, fmt.Errorf("failed to list sync queue: %w", err)
	}

	return items, total, nil
}
