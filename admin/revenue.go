package admin

import (
	"context"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/kereal/rs8kvn_bot/internal/database"
	"github.com/kereal/rs8kvn_bot/internal/logger"
)

// revenueCurrencyRe is the allowed request currency: three Latin letters
// (RUB, XTR, USD...). Everything else is bad_request.
var revenueCurrencyRe = regexp.MustCompile(`^[A-Za-z]{3}$`)

// RevenueStore is the narrow read contract of the revenue aggregate. The
// concrete *database.Service satisfies it; the screen never writes anywhere.
type RevenueStore interface {
	GetRevenueStats(ctx context.Context, days int, currency string, now time.Time) (database.RevenueStats, error)
}

// Screen constants for the days window (P7-style bounds: clamp, never reject
// an out-of-range window; malformed values still answer bad_request).
const (
	revenueDefaultDays = 30
	revenueMinDays     = 1
	revenueMaxDays     = 365
)

// revenueResponse is the wire shape of GET /admin/api/revenue. Days are
// consecutive UTC dates ending today, zero-filled for days without paid
// orders — the view renders the chart without gap handling. Every amount and
// counter belongs to exactly one currency (Currency); Currencies lists all
// currencies of paid orders in the period regardless of the selection.
type revenueResponse struct {
	Days       []revenueDay  `json:"days"`
	Totals     revenueTotals `json:"totals"`
	Currency   string        `json:"currency"`
	Currencies []string      `json:"currencies"`
}

type revenueDay struct {
	Date         string `json:"date"`
	Orders       int64  `json:"orders"`
	RevenueCents int64  `json:"revenue_cents"`
}

// revenueTotals are gross/refund/net of one currency. revenue_cents keeps the
// old gross name (the UI and the contract test already rely on it); the new
// fields name the semantics explicitly.
type revenueTotals struct {
	PaidOrders        int64 `json:"paid_orders"`
	RevenueCents      int64 `json:"revenue_cents"`
	GrossRevenueCents int64 `json:"gross_revenue_cents"`
	AvgCheckCents     int64 `json:"avg_check_cents"`
	Canceled          int64 `json:"canceled"`
	Expired           int64 `json:"expired"`
	RefundedCents     int64 `json:"refunded_cents"`
	NetRevenueCents   int64 `json:"net_revenue_cents"`
	RefundCount       int64 `json:"refund_count"`
	ChargebackCount   int64 `json:"chargeback_count"`
}

func (s *Server) handleRevenue(w http.ResponseWriter, r *http.Request) {
	// A narrow seam of the revenue screen. All server store fields hold the same
	// concrete *database.Service (NewServer), so GetRevenueStats is taken from
	// the orders screen field via a type assertion: no separate field in Server
	// is introduced — only the integrator in admin/server.go changes.
	store, ok := s.orders.(RevenueStore)
	if !ok {
		logger.Error("admin: orders store does not implement RevenueStore")
		writeError(w, http.StatusInternalServerError, "internal", "revenue store unavailable")
		return
	}

	days := revenueDefaultDays
	if raw := r.URL.Query().Get("days"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "days must be an integer")
			return
		}
		days = min(max(parsed, revenueMinDays), revenueMaxDays)
	}

	// The aggregate currency: empty — auto-selection in the storage (RUB if
	// present, otherwise the first in stable order). The format is three Latin
	// letters (RUB, XTR, USD...): everything else is bad_request, not an empty
	// result.
	currency := ""
	if raw := r.URL.Query().Get("currency"); raw != "" {
		if !revenueCurrencyRe.MatchString(raw) {
			writeError(w, http.StatusBadRequest, "bad_request", "currency must be a 3-letter code")
			return
		}
		currency = strings.ToUpper(raw)
	}

	stats, err := store.GetRevenueStats(r.Context(), days, currency, time.Now().UTC())
	if err != nil {
		s.writeStoreError(w, "get revenue stats", err)
		return
	}

	daysPayload := make([]revenueDay, len(stats.Days))
	for i, day := range stats.Days {
		daysPayload[i] = revenueDay{
			Date:         day.Date,
			Orders:       day.Orders,
			RevenueCents: day.RevenueCents,
		}
	}

	// An empty list is returned as [], not null: the panel iterates over it.
	if stats.Currencies == nil {
		stats.Currencies = []string{}
	}

	writeJSON(w, http.StatusOK, revenueResponse{
		Days: daysPayload,
		Totals: revenueTotals{
			PaidOrders:        stats.Totals.PaidOrders,
			RevenueCents:      stats.Totals.RevenueCents,
			GrossRevenueCents: stats.Totals.RevenueCents,
			AvgCheckCents:     stats.Totals.AvgCheckCents,
			Canceled:          stats.Totals.Canceled,
			Expired:           stats.Totals.Expired,
			RefundedCents:     stats.Totals.RefundedCents,
			NetRevenueCents:   stats.Totals.NetRevenueCents,
			RefundCount:       stats.Totals.RefundCount,
			ChargebackCount:   stats.Totals.ChargebackCount,
		},
		Currency:   stats.Currency,
		Currencies: stats.Currencies,
	})
}
