package database

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
)

// SubscriptionFilter — filters for the "Subscriptions" screen. Zero value =
// no filter. String field validation (status, sort column) lives in the
// handler (whitelists); here there is only SQL.
type SubscriptionFilter struct {
	Status     string        // "" | active | expired | paused | canceled | revoked
	PlanID     *uint         // exact plan_id
	Query      string        // telegram_id (digits) | username (LIKE) | subscription_id (exact)
	ExpiringIn time.Duration // expires_at within (now, now+h)
	Sort       string        // id | created_at | expires_at | last_request
	Desc       bool
	Limit      int
	Offset     int
}

// SubscriptionOverview — a subscription with denormalized fields for the
// panel. Heavy fields (devices, ips, JSON) are not returned in the list.
type SubscriptionOverview struct {
	ID             uint
	TelegramID     int64
	Username       string
	SubscriptionID string
	Status         string
	PlanID         *uint
	PlanName       string
	ExpiresAt      *time.Time
	LastRequest    *time.Time
	NodesActive    int64
	NodesTotal     int64
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// SubscriptionNodeView — one row of the node table in the subscription
// detail.
type SubscriptionNodeView struct {
	NodeID    uint
	NodeName  string
	Status    string
	LastError *string
}

// subscriptionOverviewSelect — the projection of one SELECT for all read
// methods of the screen. Node counters are computed by a subquery over
// subscription_nodes with group by subscription_id: one JOIN instead of
// row-by-row queries (N+1 is forbidden).
const subscriptionOverviewSelect = `subscriptions.id, subscriptions.telegram_id, subscriptions.username,
	subscriptions.subscription_id, subscriptions.status, subscriptions.plan_id,
	subscriptions.expires_at, subscriptions.last_request,
	subscriptions.created_at, subscriptions.updated_at,
	plans.name AS plan_name,
	COALESCE(node_stats.nodes_active, 0) AS nodes_active,
	COALESCE(node_stats.nodes_total, 0) AS nodes_total`

// subscriptionNodeStats — a subquery of node counters. The JOIN is by the
// numeric id: subscription_nodes.subscription_id references
// subscriptions.id, not the string public identifier (migration 018).
const subscriptionNodeStats = `(SELECT subscription_id,
		SUM(CASE WHEN status = 'active' THEN 1 ELSE 0 END) AS nodes_active,
		COUNT(*) AS nodes_total
	FROM subscription_nodes
	GROUP BY subscription_id) AS node_stats`

// buildSubscriptionAdminQuery returns a fresh chain with the shared WHERE
// and JOINs. It is used for both COUNT and SELECT: WHERE is described once,
// so the filters of total and items cannot diverge. Sorting and pagination
// are applied by the caller (COUNT does not accept them).
func buildSubscriptionAdminQuery(s *Service, ctx context.Context, f SubscriptionFilter) *gorm.DB {
	q := s.db.WithContext(ctx).Model(&Subscription{}).
		Joins("LEFT JOIN plans ON plans.id = subscriptions.plan_id").
		Joins("LEFT JOIN " + subscriptionNodeStats + " ON node_stats.subscription_id = subscriptions.id")

	if f.Status != "" {
		q = q.Where("subscriptions.status = ?", f.Status)
	}

	if f.PlanID != nil {
		q = q.Where("subscriptions.plan_id = ?", *f.PlanID)
	}

	if f.Query != "" {
		if tgid, ok := numericSubscriptionQuery(f.Query); ok {
			q = q.Where("subscriptions.telegram_id = ?", tgid)
		} else {
			// String query: an exact match on the public
			// subscription_id or a partial match on username — in a single
			// WHERE, so an eyeball search finds both entities.
			q = q.Where("(subscriptions.subscription_id = ? OR subscriptions.username LIKE ? ESCAPE '\\')", f.Query, "%"+escapeLikePattern(f.Query)+"%")
		}
	}

	if f.ExpiringIn > 0 {
		now := time.Now().UTC()
		q = q.Where("subscriptions.expires_at > ? AND subscriptions.expires_at <= ?", now, now.Add(f.ExpiringIn))
	}

	return q
}

// numericSubscriptionQuery recognizes a signed-digit search (trial
// subscriptions have negative telegram_ids). An int64 overflow is treated
// as a username search, not an error.
func numericSubscriptionQuery(q string) (int64, bool) {
	digits := strings.TrimPrefix(q, "-")
	if digits == "" {
		return 0, false
	}
	for _, r := range digits {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	tgid, err := strconv.ParseInt(q, 10, 64)
	if err != nil {
		return 0, false
	}
	return tgid, true
}

// ListSubscriptionOverviews returns a page of subscriptions with
// denormalized fields and the total row count for the same filters. Exactly
// two SQL queries (count + select), no N+1. The chain is built twice
// deliberately: GORM inherits accumulated clauses on a repeated terminal
// call, while independent chains are deterministic.
func (s *Service) ListSubscriptionOverviews(ctx context.Context, f SubscriptionFilter) (items []SubscriptionOverview, total int64, err error) {
	err = buildSubscriptionAdminQuery(s, ctx, f).Count(&total).Error
	if err != nil {
		return nil, 0, fmt.Errorf("failed to count subscriptions: %w", err)
	}

	sort := f.Sort
	if sort == "" {
		sort = "id"
	}
	dir := "ASC"
	if f.Desc {
		dir = "DESC"
	}

	err = buildSubscriptionAdminQuery(s, ctx, f).
		Select(subscriptionOverviewSelect).
		Order("subscriptions." + sort + " " + dir).
		Limit(f.Limit).
		Offset(f.Offset).
		Scan(&items).Error
	if err != nil {
		return nil, 0, fmt.Errorf("failed to list subscriptions: %w", err)
	}

	return items, total, nil
}

// GetSubscriptionDetail returns a subscription for the detail screen
// together with the list of its nodes (with names from nodes). If there is
// no subscription — ErrSubscriptionNotFound; the node list is empty, but
// not nil.
func (s *Service) GetSubscriptionDetail(ctx context.Context, id uint) (*SubscriptionOverview, []SubscriptionNodeView, error) {
	var row SubscriptionOverview

	err := buildSubscriptionAdminQuery(s, ctx, SubscriptionFilter{}).
		Select(subscriptionOverviewSelect).
		Where("subscriptions.id = ?", id).
		Take(&row).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil, ErrSubscriptionNotFound
		}
		return nil, nil, fmt.Errorf("failed to get subscription detail %d: %w", id, err)
	}

	nodes, err := s.listSubscriptionNodeViews(ctx, row.ID)
	if err != nil {
		return nil, nil, err
	}

	return &row, nodes, nil
}

// listSubscriptionNodeViews loads node bindings with one query: names come
// via LEFT JOIN (a binding may reference a deleted node).
func (s *Service) listSubscriptionNodeViews(ctx context.Context, subscriptionID uint) ([]SubscriptionNodeView, error) {
	var nodes []SubscriptionNodeView

	err := s.db.WithContext(ctx).
		Table("subscription_nodes").
		Select(`subscription_nodes.node_id,
			COALESCE(nodes.name, '') AS node_name,
			subscription_nodes.status,
			subscription_nodes.last_error`).
		Joins("LEFT JOIN nodes ON nodes.id = subscription_nodes.node_id").
		Where("subscription_nodes.subscription_id = ?", subscriptionID).
		Order("subscription_nodes.node_id ASC").
		Scan(&nodes).Error
	if err != nil {
		return nil, fmt.Errorf("failed to list subscription nodes for %d: %w", subscriptionID, err)
	}

	if nodes == nil {
		nodes = []SubscriptionNodeView{}
	}

	return nodes, nil
}
