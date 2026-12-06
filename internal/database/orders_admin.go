package database

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
)

// OrderAdminFilter — filters for the "Orders" screen. Zero value = no
// filter. String field validation lives in the handler (P8 whitelists);
// here there is only SQL.
type OrderAdminFilter struct {
	ID     *uint  // exact orders.id (global "order:42" search)
	Status string // "" | pending | paid | expired | canceled
	// Uncertain — the manual reconciliation flag: true = only orders with
	// payment_creation_uncertain, false = only unambiguous ones, nil = all.
	Uncertain *bool
	Query     string     // telegram_id (digits) or provider_payment_id
	From      *time.Time // created_at window, from inclusive
	To        *time.Time // to inclusive (end of day)
	Sort      string     // id | created_at | paid_at | amount_cents
	Desc      bool
	Limit     int
	Offset    int
}

// OrderOverview — an order with denormalized fields for the panel.
type OrderOverview struct {
	Order

	TelegramID   int64  // from subscriptions (JOIN)
	PlanName     string // from products -> plans (JOIN)
	ProductName  string // from products (JOIN)
	DurationDays int    // from products (JOIN)
}

// orderOverviewSelect — the projection of one SELECT for all read methods
// of the screen. orders.* exposes the columns of the Order model, aliases
// are the denormalized fields.
const orderOverviewSelect = `orders.*, subscriptions.telegram_id AS telegram_id,
	products.name AS product_name, products.duration_days AS duration_days,
	plans.name AS plan_name`

// buildOrderAdminQuery returns a fresh chain with the shared WHERE
// (status, search, date window) and JOINs. It is used for both COUNT and
// SELECT — the filters of total and items cannot diverge: WHERE is
// described once. Sorting and pagination are applied by the caller (COUNT
// does not accept them).
func buildOrderAdminQuery(s *Service, ctx context.Context, f OrderAdminFilter) *gorm.DB {
	q := s.db.WithContext(ctx).Model(&Order{}).
		Joins("LEFT JOIN subscriptions ON subscriptions.id = orders.subscription_id").
		Joins("LEFT JOIN products ON products.id = orders.product_id").
		Joins("LEFT JOIN plans ON products.plan_id = plans.id")

	if f.ID != nil {
		q = q.Where("orders.id = ?", *f.ID)
	}

	if f.Status != "" {
		q = q.Where("orders.status = ?", f.Status)
	}

	if f.Uncertain != nil {
		q = q.Where("orders.payment_creation_uncertain = ?", *f.Uncertain)
	}

	if f.Query != "" {
		if tgid, ok := numericTelegramID(f.Query); ok {
			// The equality on telegram_id uses idx_subscriptions_telegram_id.
			q = q.Where(
				"(CAST(subscriptions.telegram_id AS TEXT) = ? OR orders.provider_payment_id LIKE ? ESCAPE '\\')",
				strconv.FormatInt(tgid, 10), "%"+escapeLikePattern(f.Query)+"%",
			)
		} else {
			q = q.Where("orders.provider_payment_id LIKE ? ESCAPE '\\'", "%"+escapeLikePattern(f.Query)+"%")
		}
	}

	if f.From != nil {
		q = q.Where("orders.created_at >= ?", *f.From)
	}
	if f.To != nil {
		q = q.Where("orders.created_at <= ?", *f.To)
	}

	return q
}

// escapeLikePattern escapes the LIKE special characters (\\, % and _) in
// user input: "100%" and "a_b" must be searched literally, not as
// patterns. The caller must add ESCAPE '\\' to the LIKE.
func escapeLikePattern(s string) string {
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "%", "\\%")

	return strings.ReplaceAll(s, "_", "\\_")
}

// numericTelegramID recognizes a signed-digit search (trial subscriptions
// have negative telegram_ids). An int64 overflow is treated as a search by
// provider_payment_id, not as an error.
func numericTelegramID(q string) (int64, bool) {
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

// ListOrderOverviews returns a page of orders with denormalized fields and
// the total row count for the same filters. Two SQL queries
// (count + select), no N+1. Calling buildOrderAdminQuery twice instead of
// reusing one chain is deterministic: GORM inherits accumulated clauses on a
// repeated terminal call on the same chain.
func (s *Service) ListOrderOverviews(ctx context.Context, f OrderAdminFilter) (items []OrderOverview, total int64, err error) {
	err = buildOrderAdminQuery(s, ctx, f).Count(&total).Error
	if err != nil {
		return nil, 0, fmt.Errorf("failed to count orders: %w", err)
	}

	sort := f.Sort
	if sort == "" {
		sort = "created_at"
	}
	dir := "ASC"
	if f.Desc {
		dir = "DESC"
	}

	err = buildOrderAdminQuery(s, ctx, f).
		Select(orderOverviewSelect).
		Order("orders." + sort + " " + dir).
		Limit(f.Limit).
		Offset(f.Offset).
		Scan(&items).Error
	if err != nil {
		return nil, 0, fmt.Errorf("failed to list orders: %w", err)
	}

	return items, total, nil
}

// GetOrderOverview returns an order with denormalized fields or
// ErrOrderNotFound if the order does not exist.
func (s *Service) GetOrderOverview(ctx context.Context, id uint) (*OrderOverview, error) {
	var row OrderOverview
	err := buildOrderAdminQuery(s, ctx, OrderAdminFilter{}).
		Select(orderOverviewSelect).
		Where("orders.id = ?", id).
		First(&row).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrOrderNotFound
		}
		return nil, fmt.Errorf("failed to get order %d: %w", id, err)
	}

	return &row, nil
}

// RevenueDay — the revenue of a single day for the "Status" screen. The
// date is a UTC string "YYYY-MM-DD": the panel draws its chart on it
// without extra processing.
type RevenueDay struct {
	Date         string
	Orders       int64
	RevenueCents int64
}

// RevenueTotals — the aggregate figures for the same period as the days.
type RevenueTotals struct {
	PaidOrders int64
	// RevenueCents — gross: the sum of the period's paid orders at full price
	// (amount_cents), the same basis as the refund facts in the audit.
	RevenueCents int64
	// AvgCheckCents — RevenueCents / PaidOrders, integer division; 0 for an
	// empty period.
	AvgCheckCents int64
	Canceled      int64
	Expired       int64
	// RefundedCents — the sum of financial refunds (refund + chargeback) in
	// the Currency currency that happened during the period. The source is
	// audit events that retention does not delete (see
	// auditRefundEvents).
	RefundedCents int64
	// NetRevenueCents — RevenueCents - RefundedCents. It may be negative if a
	// refund during the period belongs to a payment from a past period.
	NetRevenueCents int64
	// RefundCount — the number of refunds during the period
	// (refund + chargeback).
	RefundCount int64
	// ChargebackCount — how many of the RefundCount came as
	// chargeback_received. A separate counter distinguishes a bank
	// chargeback from a plain refund.
	ChargebackCount int64
}

// RevenueStats — the monetary aggregates for GET /admin/api/revenue.
// Pending orders do not form revenue and are not part of totals. Monetary
// amounts and the payment count strictly belong to the single Currency
// currency; canceled/expired stay operational counters for the period and
// are not measured in currency.
type RevenueStats struct {
	Days   []RevenueDay
	Totals RevenueTotals
	// Currency — the currency all amounts and counters relate to: the
	// requested one, the automatically selected one (RUB if any payment or
	// refund of the period is in RUB, otherwise the first in a stable order),
	// or "" when no currency was requested and the period has neither payments
	// nor refunds.
	Currency string
	// Currencies — all currencies of the period's payments and refunds in a
	// stable (alphabetical) order; the list does not depend on the selected
	// currency.
	Currencies []string
}

// revenueDayRow — a GROUP BY date(paid_at) row from SQLite.
type revenueDayRow struct {
	Day     string
	Orders  int64
	Revenue int64
}

// revenuePaidTotalsRow — the aggregates of paid orders in one SELECT.
type revenuePaidTotalsRow struct {
	PaidOrders int64
	Revenue    int64
}

// revenueStatusCountsRow — canceled/expired for the period in one SELECT.
type revenueStatusCountsRow struct {
	Canceled int64
	Expired  int64
}

// revenueExpr — the revenue of a single paid order: the full order amount
// (amount_cents). callback_amount_cents is the actual credit after the
// provider's fee; it is not reflected in revenue because a refund (a
// refund fact in audit_log) is also recorded by amount_cents — otherwise a
// full refund would show gross != refund and net != 0. The real debit
// stays only in the order display ("СПИСАНО"), not in the financial
// aggregates.
const revenueExpr = `amount_cents`

// auditRefundEvents — financial refunds in the audit log. There is no
// dedicated column in orders (owner's decision: no migration), so the only
// durable source of a refund fact is these events. Retention does not
// delete them (auditRetentionExemptEvents): the refund amount must outlive
// the retention period.
var auditRefundEvents = []string{
	AuditEventPaymentRefunded,
	AuditEventPaymentAutoRefunded,
	AuditEventChargebackReceived,
}

// auditRefundDetails — the details fields that carry the financial refund
// fact.
type auditRefundDetails struct {
	AmountCents int64  `json:"amount_cents"`
	Currency    string `json:"currency"`
	Downgraded  bool   `json:"downgraded"`
}

// OrderRefund — a financial refund of an order read from audit_log. The
// order screen shows it as history: the panel does not initiate refunds.
type OrderRefund struct {
	Event       string
	AmountCents int64
	Currency    string
	// Downgraded — the subscription was downgraded to free in the same
	// transaction.
	Downgraded bool
	ActorType  string
	CreatedAt  time.Time
}

// revenueRefundTotals — the aggregates of refunds in the selected currency
// for the period.
type revenueRefundTotals struct {
	RefundedCents   int64
	RefundCount     int64
	ChargebackCount int64
}

// parseRefundDetails parses the details of a refund event. Empty/corrupt
// details or a missing amount or currency yield ok=false: a fact without
// money does not enter the aggregate (the amount is in minor units, so 0
// also means "no amount").
func parseRefundDetails(raw string) (auditRefundDetails, bool) {
	var details auditRefundDetails
	err := json.Unmarshal([]byte(raw), &details)
	if err != nil {
		return details, false
	}

	if details.Currency == "" || details.AmountCents <= 0 {
		return details, false
	}

	return details, true
}

// loadRevenueRefunds reads the period's refunds from the audit log and
// spreads them by currency. Refunds are rare, so the rows are parsed in
// Go: SQLite JSON functions are not needed and parsing details stays
// explicit. Refund currencies participate in choosing the aggregate
// currency: a period with refunds but without payments must not lose its
// net revenue.
func (s *Service) loadRevenueRefunds(ctx context.Context, from, to time.Time) (map[string]revenueRefundTotals, error) {
	var rows []AuditLog

	err := s.db.WithContext(ctx).
		Select("event", "details", "created_at").
		Where("event IN ?", auditRefundEvents).
		Where("created_at >= ? AND created_at < ?", from, to).
		Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("failed to load refunds: %w", err)
	}

	byCurrency := make(map[string]revenueRefundTotals, 2)
	for _, row := range rows {
		details, ok := parseRefundDetails(row.Details)
		if !ok {
			continue
		}

		totals := byCurrency[details.Currency]
		totals.RefundedCents += details.AmountCents
		totals.RefundCount++
		if row.Event == AuditEventChargebackReceived {
			totals.ChargebackCount++
		}
		byCurrency[details.Currency] = totals
	}

	return byCurrency, nil
}

// pickRevenueCurrency selects the aggregate currency when the client did
// not set one: RUB if any paid order of the period is in RUB, otherwise
// the first in a stable (alphabetical) order; an empty list is an empty
// string.
func pickRevenueCurrency(currencies []string) string {
	for _, c := range currencies {
		if c == "RUB" {
			return "RUB"
		}
	}
	if len(currencies) > 0 {
		return currencies[0]
	}
	return ""
}

// GetRevenueStats returns the daily revenue and aggregate figures for the
// last days (including "today" — now, UTC) in the requested currency.
// days < 1 is treated as 1. An empty currency means auto-selection: RUB if
// any payment or refund of the period is in RUB, otherwise the first
// currency in a stable (alphabetical) order; without them Currency stays
// empty. A requested currency that is not among the payments gives zero
// statistics for that currency and the full Currencies list. All amounts,
// the payment count and the average check are filtered by the selected
// currency and do not mix currencies. canceled/expired are general
// operational counters for the period.
//
// Revenue is two-level: RevenueCents is gross over the period's payments,
// RefundedCents is the refunds that happened during the period
// (refund + chargeback), NetRevenueCents is their difference. A refund
// comes from audit_log, so a refund during the period may relate to a
// payment from a past period — this is the period of the refund, not of
// the payment.
//
// The payment fact is determined by paid_at, not by the current status: a
// refund and a chargeback move the order to canceled, preserving paid_at,
// and a payment of 100 ₽ with a refund of 100 ₽ must remain
// gross=100, refund=100, net=0. Therefore a canceled order with a filled
// paid_at is part of the revenue, and "paid and then expired" is too
// (paid_at is not reset). Pending/expired without paid_at is not.
//
// Days without paid orders are filled with zeros in Go — SQL does not
// produce empty days. Canceled and expired ones are counted by created_at
// in the same window (their paid_at is not filled); paid ones by paid_at.
// now is passed by the caller (the handler uses time.Now().UTC()): the
// window is fixed once and cannot diverge between SQL queries at a
// midnight boundary.
func (s *Service) GetRevenueStats(ctx context.Context, days int, currency string, now time.Time) (RevenueStats, error) {
	if days < 1 {
		days = 1
	}

	today := now.UTC().Truncate(24 * time.Hour)
	from := today.AddDate(0, 0, -(days - 1))
	to := today.AddDate(0, 0, 1) // to is the exclusive boundary of the next day

	// All currencies of the period's payments in a stable order. Currency
	// selection is made by payments (paid_at), not by the current status: a
	// refund must not hide the currency of an already completed payment.
	var currencies []string
	err := s.db.WithContext(ctx).Raw(`
		SELECT DISTINCT currency FROM orders
		WHERE paid_at IS NOT NULL AND paid_at >= ? AND paid_at < ?
		ORDER BY currency`, from, to).Scan(&currencies).Error
	if err != nil {
		return RevenueStats{}, fmt.Errorf("failed to list revenue currencies: %w", err)
	}

	refundsByCurrency, err := s.loadRevenueRefunds(ctx, from, to)
	if err != nil {
		return RevenueStats{}, err
	}

	// Refund currencies are part of the set: otherwise a refund during a
	// period without payments would lose its net revenue on auto-selection.
	for cur := range refundsByCurrency {
		if !slices.Contains(currencies, cur) {
			currencies = append(currencies, cur)
		}
	}
	slices.Sort(currencies)

	selected := currency
	if selected == "" {
		selected = pickRevenueCurrency(currencies)
	}

	var rows []revenueDayRow
	err = s.db.WithContext(ctx).Raw(`
		SELECT date(paid_at) AS day, COUNT(*) AS orders, SUM(`+revenueExpr+`) AS revenue
		FROM orders
		WHERE paid_at IS NOT NULL AND currency = ? AND paid_at >= ? AND paid_at < ?
		GROUP BY date(paid_at)`, selected, from, to).Scan(&rows).Error
	if err != nil {
		return RevenueStats{}, fmt.Errorf("failed to aggregate daily revenue: %w", err)
	}

	// Fill all days of the period with zeros and overlay the SQL results by
	// date.
	byDay := make(map[string]revenueDayRow, len(rows))
	for _, row := range rows {
		byDay[row.Day] = row
	}
	dayList := make([]RevenueDay, 0, days)
	for d := from; d.Before(to); d = d.AddDate(0, 0, 1) {
		key := d.Format("2006-01-02")
		day := RevenueDay{Date: key}
		if row, ok := byDay[key]; ok {
			day.Orders = row.Orders
			day.RevenueCents = row.Revenue
		}
		dayList = append(dayList, day)
	}

	var paid revenuePaidTotalsRow
	err = s.db.WithContext(ctx).Raw(`
		SELECT COUNT(*) AS paid_orders, COALESCE(SUM(`+revenueExpr+`), 0) AS revenue
		FROM orders
		WHERE paid_at IS NOT NULL AND currency = ? AND paid_at >= ? AND paid_at < ?`,
		selected, from, to).Scan(&paid).Error
	if err != nil {
		return RevenueStats{}, fmt.Errorf("failed to aggregate paid totals: %w", err)
	}

	var counts revenueStatusCountsRow
	err = s.db.WithContext(ctx).Raw(`
		SELECT
			COALESCE(SUM(CASE WHEN status = ? THEN 1 ELSE 0 END), 0) AS canceled,
			COALESCE(SUM(CASE WHEN status = ? THEN 1 ELSE 0 END), 0) AS expired
		FROM orders
		WHERE created_at >= ? AND created_at < ?`,
		OrderStatusCanceled, OrderStatusExpired, from, to).Scan(&counts).Error
	if err != nil {
		return RevenueStats{}, fmt.Errorf("failed to count canceled/expired orders: %w", err)
	}

	refunds := refundsByCurrency[selected]

	stats := RevenueStats{
		Days: dayList,
		Totals: RevenueTotals{
			PaidOrders:      paid.PaidOrders,
			RevenueCents:    paid.Revenue,
			AvgCheckCents:   avgCheck(paid.Revenue, paid.PaidOrders),
			Canceled:        counts.Canceled,
			Expired:         counts.Expired,
			RefundedCents:   refunds.RefundedCents,
			NetRevenueCents: paid.Revenue - refunds.RefundedCents,
			RefundCount:     refunds.RefundCount,
			ChargebackCount: refunds.ChargebackCount,
		},
		Currency:   selected,
		Currencies: currencies,
	}

	return stats, nil
}

// ListOrderRefunds returns the financial refunds of a specific order from
// the audit log in chronological order. The panel shows them as history:
// no write path lives here.
func (s *Service) ListOrderRefunds(ctx context.Context, orderID uint) ([]OrderRefund, error) {
	var rows []AuditLog

	err := s.db.WithContext(ctx).
		Select("event", "details", "actor_type", "created_at").
		Where("entity_type = ? AND entity_id = ? AND event IN ?",
			EntityOrder, strconv.FormatUint(uint64(orderID), 10), auditRefundEvents).
		Order("created_at ASC, id ASC").
		Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("failed to list refunds for order %d: %w", orderID, err)
	}

	refunds := make([]OrderRefund, 0, len(rows))
	for _, row := range rows {
		details, ok := parseRefundDetails(row.Details)
		if !ok {
			continue
		}

		refunds = append(refunds, OrderRefund{
			Event:       row.Event,
			AmountCents: details.AmountCents,
			Currency:    details.Currency,
			Downgraded:  details.Downgraded,
			ActorType:   string(row.ActorType),
			CreatedAt:   row.CreatedAt.UTC(),
		})
	}

	return refunds, nil
}

// avgCheck — the average check as an integer (rounded down); 0 without
// orders.
func avgCheck(revenue, orders int64) int64 {
	if orders == 0 {
		return 0
	}

	return revenue / orders
}
