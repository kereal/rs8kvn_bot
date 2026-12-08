// Package service contains subscription, payment, and synchronization business logic.
package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/kereal/rs8kvn_bot/internal/config"
	"github.com/kereal/rs8kvn_bot/internal/database"
	"github.com/kereal/rs8kvn_bot/internal/interfaces"
	"github.com/kereal/rs8kvn_bot/internal/logger"
	"github.com/kereal/rs8kvn_bot/internal/metrics"
	"github.com/kereal/rs8kvn_bot/internal/utils"
	"github.com/kereal/rs8kvn_bot/internal/vpn"

	"go.uber.org/zap"
	"gorm.io/gorm"
)

// AuditAdminIDKey — ключ контекста с Telegram-ID администратора, выполнившего
// команду. Устанавливается bot-слоем в HandleDelete/HandleSetPlan; сервисный
// слой читает его для actor_id событий аудита.
type auditAdminIDKeyType struct{}

var AuditAdminIDKey = auditAdminIDKeyType{}

// WithAuditAdmin возвращает контекст с Telegram-ID админа для аудита.
func WithAuditAdmin(ctx context.Context, telegramID int64) context.Context {
	return context.WithValue(ctx, AuditAdminIDKey, telegramID)
}

// SubscriptionService coordinates subscription persistence, VPN provisioning,
// cache invalidation, metrics, and referral/trial lifecycle operations.
type SubscriptionService struct {
	db           interfaces.SubscriptionStore
	reminderRepo interfaces.SubscriptionReminderBits
	trafficRepo  interfaces.TrafficReminderRepository
	clients      NodeClients
	nodes        []database.Node
	// runtime, when set, overrides clients/nodes with the live snapshot the
	// admin panel refreshes after a node mutation (no restart needed).
	runtime           *NodeRuntime
	cfg               *config.Config
	invalidate        func(telegramID int64)
	invalidateBySubID func(subID string)
	syncService       *SyncService
	bot               interfaces.BotAPI
}

// logAudit записывает событие аудита best-effort: ошибка журнала логируется
// и не влияет на бизнес-операцию (см. Error Handling Conventions в AGENTS.md).
func (s *SubscriptionService) logAudit(ctx context.Context, e *database.AuditLog) {
	if e == nil {
		return
	}

	err := s.db.InsertAuditLog(ctx, e)
	if err != nil {
		logger.Warn("audit log write failed",
			zap.String("event", e.Event),
			zap.Error(err))
	}
}

// CreateResult contains the subscription and referral information produced by
// creating or recovering a user subscription.
type CreateResult struct {
	Subscription    *database.Subscription
	SubscriptionURL string
	ReferrerTGID    int64
}

// XUIEmail returns an email suitable for use as XUI client email.
func XUIEmail(username string, telegramID int64) string {
	if utils.IsRealUsername(username) {
		return username
	}

	return fmt.Sprintf("tgId_%d", telegramID)
}

// NewSubscriptionService creates a SubscriptionService configured with the
// given database, runtime node registry, nodes, and application configuration.
func NewSubscriptionService(db interfaces.SubscriptionStore, clients NodeClients, nodes []database.Node, cfg *config.Config) *SubscriptionService {
	return &SubscriptionService{
		db:           db,
		reminderRepo: db,
		trafficRepo:  db,
		clients:      clients,
		nodes:        nodes,
		cfg:          cfg,
	}
}

// SetNodeRuntime attaches the live node registry. After this call every
// provisioning path reads the current snapshot instead of the startup values.
func (s *SubscriptionService) SetNodeRuntime(runtime *NodeRuntime) {
	s.runtime = runtime
}

// nodeSnapshot resolves the node configuration for one operation. The copy is
// intentional: a concurrent admin edit swaps the registry, never the values a
// caller already holds.
func (s *SubscriptionService) nodeSnapshot() ([]database.Node, NodeClients) {
	if s.runtime != nil {
		return s.runtime.Snapshot()
	}

	return s.nodes, s.clients
}

// nodeClients is the shorthand used on the per-node paths.
func (s *SubscriptionService) nodeClients() NodeClients {
	_, clients := s.nodeSnapshot()

	return clients
}

// SetBot links the Telegram bot client to the subscription service.
func (s *SubscriptionService) SetBot(bot interfaces.BotAPI) {
	s.bot = bot
}

// SetSyncService links the subscription service to the sync module.
func (s *SubscriptionService) SetSyncService(svc *SyncService) {
	s.syncService = svc
}

// activeNodes returns nodes that are active and have a host configured.
func (s *SubscriptionService) activeNodes() []database.Node {
	var result []database.Node

	nodes, _ := s.nodeSnapshot()
	for _, node := range nodes {
		if node.IsActive && node.Host != "" {
			result = append(result, node)
		}
	}

	return result
}

// trialNodes returns nodes linked to the trial plan.
// Returns an error if the trial plan has no linked nodes (fail-fast).
func (s *SubscriptionService) trialNodes(ctx context.Context) ([]database.Node, error) {
	nodes, err := s.db.GetNodesByPlanName(ctx, database.TrialPlanName)
	if err != nil {
		return nil, fmt.Errorf("load trial nodes: %w", err)
	}

	if len(nodes) == 0 {
		return nil, fmt.Errorf("trial plan has no linked nodes")
	}

	return nodes, nil
}

// Create provisions a new free-plan subscription. inviteCode, when non-empty,
// is resolved atomically inside the DB transaction and persisted in
// sub.InviteCode / sub.ReferredBy. The resolved ReferrerTGID (nil if unset) is
// returned in CreateResult so callers can update aggregate referral state.
// VPN node access is provisioned asynchronously via the sync module.
func (s *SubscriptionService) Create(ctx context.Context, telegramID int64, username, inviteCode string) (*CreateResult, error) {
	username = XUIEmail(username, telegramID)

	existing, err := s.db.GetByTelegramID(ctx, telegramID)
	if err == nil {
		err = s.ensureSubscriptionNodes(ctx, existing)
		if err != nil {
			return nil, fmt.Errorf("ensure subscription nodes: %w", err)
		}

		referrerID := int64(0)
		if existing.ReferredBy != nil {
			referrerID = *existing.ReferredBy
		}

		return &CreateResult{
			Subscription:    existing,
			SubscriptionURL: s.cfg.SubURL(existing.SubscriptionID),
			ReferrerTGID:    referrerID,
		}, nil
	}

	if !errors.Is(err, database.ErrSubscriptionNotFound) && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, fmt.Errorf("lookup subscription: %w", err)
	}

	// No active subscription. If a non-active one exists (e.g. left "revoked"
	// after a partially-failed delete), reanimate it instead of inserting a
	// duplicate row that would violate telegram_id uniqueness.
	existingAny, anyErr := s.db.GetAnyByTelegramID(ctx, telegramID)
	if anyErr == nil {
		reanimated, reErr := s.reanimateRevokedSubscription(ctx, existingAny, inviteCode)
		if reErr != nil {
			return nil, fmt.Errorf("reanimate subscription: %w", reErr)
		}

		referrerID := int64(0)
		if reanimated.ReferredBy != nil {
			referrerID = *reanimated.ReferredBy
		}

		return &CreateResult{
			Subscription:    reanimated,
			SubscriptionURL: s.cfg.SubURL(reanimated.SubscriptionID),
			ReferrerTGID:    referrerID,
		}, nil
	}

	if !errors.Is(anyErr, database.ErrSubscriptionNotFound) && !errors.Is(anyErr, gorm.ErrRecordNotFound) {
		return nil, fmt.Errorf("lookup subscription (any status): %w", anyErr)
	}

	plan, err := s.db.GetPlanByName(ctx, database.FreePlanName)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve free plan: %w", err)
	}

	clientID, err := utils.GenerateUUID()
	if err != nil {
		return nil, fmt.Errorf("generate client id: %w", err)
	}

	subID, err := utils.GenerateSubID()
	if err != nil {
		return nil, fmt.Errorf("generate sub id: %w", err)
	}

	sub := &database.Subscription{
		TelegramID:     telegramID,
		Username:       username,
		ClientID:       clientID,
		SubscriptionID: subID,
		PlanID:         plan.ID,
		Status:         string(database.SubscriptionStatusActive),
	}

	err = s.db.CreateSubscription(ctx, sub, inviteCode)
	if err != nil {
		return nil, fmt.Errorf("create subscription: %w", err)
	}

	err = s.ensureSubscriptionNodes(ctx, sub)
	if err != nil {
		return nil, fmt.Errorf("ensure subscription nodes: %w", err)
	}

	s.logAudit(ctx, database.AuditSubscriptionCreated(sub, inviteCode))

	referrerID := int64(0)
	if sub.ReferredBy != nil {
		referrerID = *sub.ReferredBy
	}

	subscriptionURL := s.cfg.SubURL(subID)
	result := &CreateResult{
		Subscription:    sub,
		SubscriptionURL: subscriptionURL,
		ReferrerTGID:    referrerID,
	}

	metrics.SubscriptionCreatesTotal.Inc()

	s.RefreshActiveSubscriptionsMetric(ctx)

	return result, nil
}

// reanimateRevokedSubscription recovers a subscription left in a non-active state
// (e.g. "revoked") after a partially-failed delete, turning it back into an
// active free-plan subscription. This avoids creating a second row for the same
// telegram_id (which would violate the telegram_id uniqueness expectation and
// could otherwise permanently block the user from re-subscribing).
//
// The existing subscription_nodes are wiped so ensureSubscriptionNodes can rebuild
// them as pending_add — leftovers from the failed delete (pending_remove) would
// otherwise make the next sync attempt to deprovision instead of re-provision.
func (s *SubscriptionService) reanimateRevokedSubscription(ctx context.Context, sub *database.Subscription, inviteCode string) (*database.Subscription, error) {
	freePlan, err := s.db.GetPlanByName(ctx, database.FreePlanName)
	if err != nil {
		return nil, fmt.Errorf("resolve free plan: %w", err)
	}

	if inviteCode != "" {
		inv, err := s.db.GetInviteByCode(ctx, inviteCode)
		if err == nil {
			inviteVal := inviteCode
			sub.InviteCode = &inviteVal
			referredBy := inv.ReferrerTGID
			sub.ReferredBy = &referredBy
		} else if !errors.Is(err, database.ErrInviteNotFound) {
			return nil, fmt.Errorf("resolve invite: %w", err)
		}
	} else {
		sub.InviteCode = nil
		sub.ReferredBy = nil
	}

	// Keep the row revoked until stale node bindings have been cleared
	// successfully; otherwise an active subscription could be returned without
	// a working VPN binding.
	sub.PlanID = freePlan.ID
	sub.Status = string(database.SubscriptionStatusActive)
	sub.ExpiresAt = nil
	sub.ProductID = nil
	sub.StartedAt = nil
	sub.PricePaidCents = 0
	sub.Currency = nil
	sub.Devices = "[]"
	sub.Ips = "[]"

	// This is a DB-setup prerequisite of the user-initiated operation. Do not
	// continue with an active subscription when cleanup fails.
	err = s.db.DeleteSubscriptionNodesBySubscriptionID(ctx, sub.ID)
	if err != nil {
		return nil, fmt.Errorf("clear subscription nodes during reanimation: %w", err)
	}

	err = s.db.UpdateSubscription(ctx, sub)
	if err != nil {
		return nil, fmt.Errorf("reanimate subscription: %w", err)
	}

	err = s.ensureSubscriptionNodes(ctx, sub)
	if err != nil {
		return nil, fmt.Errorf("ensure subscription nodes: %w", err)
	}

	s.logAudit(ctx, database.AuditSubscriptionReanimated(sub))

	metrics.SubscriptionReanimationsTotal.Inc()

	s.RefreshActiveSubscriptionsMetric(ctx)

	return sub, nil
}

// DowngradeToFreePlan resets a subscription to the free plan and deprovisions
// premium VPN access. Used when a paid order is chargebacked: the user loses
// premium access but retains the free tier. Returns the updated subscription.
//
// With the sync service wired, premium node bindings are first transitioned to
// pending_remove and free-plan bindings to pending_add via ApplyPlanToSubscription,
// then SyncSubscription physically deletes the VPN clients from the premium
// panels. Without the sync service (tests / before wiring) the node bindings are
// rebuilt in place and the background worker reconciles panels later.
func (s *SubscriptionService) DowngradeToFreePlan(ctx context.Context, sub *database.Subscription) (*database.Subscription, error) {
	if sub == nil {
		return nil, errors.New("downgrade: subscription is nil")
	}

	freePlan, err := s.db.GetPlanByName(ctx, database.FreePlanName)
	if err != nil {
		return nil, fmt.Errorf("downgrade: resolve free plan: %w", err)
	}

	// Reset subscription to free-plan defaults.
	sub.PlanID = freePlan.ID
	sub.Status = string(database.SubscriptionStatusActive)
	sub.ExpiresAt = nil
	sub.ProductID = nil
	sub.StartedAt = nil
	sub.PricePaidCents = 0
	sub.Currency = nil

	err = s.db.UpdateSubscription(ctx, sub)
	if err != nil {
		return nil, fmt.Errorf("downgrade: update subscription: %w", err)
	}

	s.logAudit(ctx, database.AuditDowngradedToFree(sub, "chargeback"))

	if s.invalidateBySubID != nil && sub.SubscriptionID != "" {
		s.invalidateBySubID(sub.SubscriptionID)
	}

	if s.syncService != nil {
		// The subscription now points at the free plan, so ApplyPlanToSubscription
		// reconciles the bindings against it: premium nodes become pending_remove
		// and missing free nodes pending_add. SyncSubscription then physically
		// removes the premium clients from the panels (best-effort; the background
		// worker retries any failed removals).
		err = s.syncService.ApplyPlanToSubscription(ctx, sub.ID)
		if err != nil {
			return nil, fmt.Errorf("downgrade: apply plan: %w", err)
		}

		err = s.syncService.SyncSubscription(ctx, sub.ID)
		if err != nil {
			logger.Warn("downgrade: sync subscription failed (will retry)",
				zap.Uint("subscription_id", sub.ID),
				zap.Error(err))
		}

		s.RefreshActiveSubscriptionsMetric(ctx)

		return sub, nil
	}

	// Fallback without the sync service (tests / before wiring): rebuild the
	// node bindings; physical panel cleanup is left to the background workers.
	err = s.db.DeleteSubscriptionNodesBySubscriptionID(ctx, sub.ID)
	if err != nil {
		logger.Warn("downgrade: failed to clear subscription nodes",
			zap.Uint("subscription_id", sub.ID),
			zap.Error(err))
	}

	err = s.ensureSubscriptionNodes(ctx, sub)
	if err != nil {
		return nil, fmt.Errorf("downgrade: ensure subscription nodes: %w", err)
	}

	s.RefreshActiveSubscriptionsMetric(ctx)

	return sub, nil
}

// markRevokedSub durably flips the subscription to revoked. This is the first
// phase of every revocation: the subserver answers 404 as soon as the row says
// revoked, independent of whether the VPN clients were already removed.
//
// The write is a CAS on status, not a full-row UPDATE: ConfirmOrderPaidCAS
// updates the same row (plan, expiry, price) under its own lock, and a stale
// full-row write from a revoke could silently undo a paid activation. Only
// status/updated_at change, and only from a state that is still revocable;
// a row already revoked or canceled reports ErrAlreadyRevoked.
func (s *SubscriptionService) markRevokedSub(ctx context.Context, sub *database.Subscription) error {
	applied, err := s.db.MarkSubscriptionRevokedCAS(ctx, sub.ID)
	if err != nil {
		return fmt.Errorf("mark revoked: %w", err)
	}

	if !applied {
		return ErrAlreadyRevoked
	}

	sub.Status = string(database.SubscriptionStatusRevoked)

	return nil
}

// queueForDeprovision marks every node binding of the subscription
// pending_remove. This is the structural DB prerequisite of every removal: the
// rows are the retry queue consumed by SyncPendingNodes, so a failure is
// returned to the caller. Without a configured sync service it returns nil
// without changing any bindings.
func (s *SubscriptionService) queueForDeprovision(ctx context.Context, subscriptionID uint) error {
	if s.syncService == nil {
		return nil
	}

	err := s.syncService.MarkAllForRemoval(ctx, subscriptionID)
	if err != nil {
		return fmt.Errorf("deprovision mark failed: %w", err)
	}

	return nil
}

// syncDeprovisionNow is the external half of deprovisioning: it asks the panels
// to delete the clients whose bindings are pending_remove. It is best-effort by
// contract — a failure leaves the rows for SyncPendingNodes to retry, so the
// error only gets logged and never surfaces to the caller. Without a configured
// sync service it does nothing.
func (s *SubscriptionService) syncDeprovisionNow(ctx context.Context, subscriptionID uint) {
	if s.syncService == nil {
		return
	}

	err := s.syncService.SyncSubscription(ctx, subscriptionID)
	if err != nil {
		logger.Warn("deprovision sync failed; background sync will retry",
			zap.Uint("subscription_id", subscriptionID),
			zap.Error(err))
	}
}

// deprovisionSub queues the removal and immediately asks the panels to delete
// the VPN clients. Used by the single-subscription teardown (admin /del).
// Queueing errors reach the caller; immediate sync failures are left for retry.
// Without a configured sync service it returns nil without removing clients.
func (s *SubscriptionService) deprovisionSub(ctx context.Context, subscriptionID uint) error {
	err := s.queueForDeprovision(ctx, subscriptionID)
	if err != nil {
		return err
	}

	s.syncDeprovisionNow(ctx, subscriptionID)

	return nil
}

// ErrAlreadyRevoked reports that the subscription is already revoked, so a
// second revoke has nothing to do. Callers map it to a 409 instead of silently
// reporting success.
var ErrAlreadyRevoked = errors.New("subscription already revoked")

// ErrDeprovisionIncomplete means the subscription was revoked, but VPN bindings
// are still queued for removal: deleting the row now would destroy the retry
// queue and leak working profiles on the panels. Callers should report "not
// yet" and let SyncPendingNodes finish the removal.
var ErrDeprovisionIncomplete = errors.New("deprovision incomplete")

// revokeAndDeprovision flips the subscription to revoked and removes its VPN
// clients. Both phases live here so the panel revoke action and the hard delete
// share exactly one implementation: without deprovisioning, an already imported
// profile keeps working while /sub answers 404.
func (s *SubscriptionService) revokeAndDeprovision(ctx context.Context, sub *database.Subscription) error {
	// Phase 1: mark revoked before any external effect.
	err := s.markRevokedSub(ctx, sub)
	if err != nil {
		return err
	}

	// Phase 2: deprovision VPN access (best-effort; background sync reconciles on failure).
	return s.deprovisionSub(ctx, sub.ID)
}

// RevokeSubscription revokes a subscription without deleting the row: the
// subserver answers 404 immediately and the VPN clients are queued for removal.
// Repeated calls report ErrAlreadyRevoked; there is no idempotent success path
// because the panel needs to distinguish "just revoked" from "already was".
func (s *SubscriptionService) RevokeSubscription(ctx context.Context, id uint) (*database.Subscription, error) {
	sub, err := s.db.GetByID(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("revoke subscription: %w", err)
	}

	if sub.Status == string(database.SubscriptionStatusRevoked) {
		return nil, ErrAlreadyRevoked
	}

	// Снимок ДО мутации: old_state аудита — это состояние, из которого подписка
	// ушла, а не результат перехода.
	before := *sub

	// Phase 1: flip the durable status before any external effect, then record
	// the revocation and drop the cached profile immediately. The audit and the
	// cache invalidation must not wait for deprovisioning: once the row says
	// revoked, the revocation is a fact even if the phase below fails and the
	// worker finishes the VPN removal later.
	err = s.markRevokedSub(ctx, sub)
	if err != nil {
		return nil, fmt.Errorf("revoke subscription: %w", err)
	}

	s.logAudit(ctx, database.AuditSubscriptionRevokedByAdmin(&before, "admin panel revoke", adminTelegramIDFromCtx(ctx)))

	if s.invalidateBySubID != nil && sub.SubscriptionID != "" {
		s.InvalidateBySubID(ctx, sub.SubscriptionID)
	}

	// Phase 2: queue VPN removal and ask the panels to delete the clients.
	// Queueing errors reach the caller (without pending_remove rows the
	// background worker has nothing to retry); the sub stays revoked and the
	// worker reconciles any profile the immediate sync missed.
	err = s.deprovisionSub(ctx, sub.ID)
	if err != nil {
		return nil, err
	}

	s.RefreshActiveSubscriptionsMetric(ctx)

	return sub, nil
}

// revokeAndDeprovisionThenDelete runs the two-phase subscription teardown used by
// DeleteByID: mark revoked, queue and attempt VPN removal, then physically delete
// the DB row and invalidate its cache. Remaining node bindings prevent deletion
// and return an error, preserving the revoked row and removal queue for retry.
// A subscription that is already revoked/canceled (CAS no-op, ErrAlreadyRevoked)
// proceeds to deprovisioning and deletion: the cleanup flow must delete
// already-revoked rows, while the 409 for a repeated revoke lives only in
// RevokeSubscription. Database and queueing errors reach the caller; successful
// earlier steps are not rolled back. Returns the deleted subscription, or nil on error.
func (s *SubscriptionService) revokeAndDeprovisionThenDelete(ctx context.Context, sub *database.Subscription) (*database.Subscription, error) {
	err := s.revokeAndDeprovision(ctx, sub)
	if err != nil && !errors.Is(err, ErrAlreadyRevoked) {
		return nil, err
	}
	// Already revoked/canceled is a normal state for the delete path: the
	// operator's cleanup flow is "revoke, then delete", and the CAS that guards
	// RevokeSubscription's idempotency (409) must not block the hard delete of
	// that same row. The 409 stays in RevokeSubscription only.

	// SyncSubscription intentionally treats external node failures as best-effort
	// and may return nil after scheduling a retry. Inspect the durable DB state
	// before deleting the subscription: pending bindings are the retry queue.
	nodes, nodesErr := s.db.GetBySubscriptionID(ctx, sub.ID)
	if nodesErr != nil {
		return nil, fmt.Errorf("deprovision: verify node bindings: %w", nodesErr)
	}
	if len(nodes) > 0 {
		return nil, fmt.Errorf("%w: %d node bindings remain", ErrDeprovisionIncomplete, len(nodes))
	}

	// Phase 3: remove the now-empty binding set before the parent row. This keeps
	// the operation valid even when SQLite foreign-key enforcement is enabled and
	// prevents a failed cleanup from destroying the retry queue.
	err = s.db.DeleteSubscriptionNodesBySubscriptionID(ctx, sub.ID)
	if err != nil {
		return nil, fmt.Errorf("delete subscription nodes: %w", err)
	}

	_, err = s.db.DeleteSubscriptionByID(ctx, sub.ID)
	if err != nil {
		return nil, fmt.Errorf("db delete: %w", err)
	}

	// История удалённой подписки остаётся в audit_log (FK нет) — это единственное
	// место, где строка subscriptions физически исчезает.
	s.logAudit(ctx, database.AuditSubscriptionDeleted(sub, adminTelegramIDFromCtx(ctx)))

	if s.invalidateBySubID != nil && sub.SubscriptionID != "" {
		s.InvalidateBySubID(ctx, sub.SubscriptionID)
	}

	s.RefreshActiveSubscriptionsMetric(ctx)

	return sub, nil
}

// DeleteByID is the ONLY real (hard) subscription deletion in the product. It is
// used by the admin /del command. Two-phase teardown is owned by
// revokeAndDeprovisionThenDelete. Everything else only changes subscription status.
func (s *SubscriptionService) DeleteByID(ctx context.Context, id uint) (*database.Subscription, error) {
	sub, err := s.db.GetByID(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("get subscription: %w", err)
	}

	return s.revokeAndDeprovisionThenDelete(ctx, sub)
}

// adminSetPlanDefaultDays is the default expiry window (in days) applied when an
// admin changes a plan without an explicit duration and the subscription has no
// future expiry to preserve.
const adminSetPlanDefaultDays = 30

// AdminSetPlanMaxDays is the upper bound for the explicit duration in /setplan.
// It guards against typos (e.g. an extra zero) silently extending a
// subscription for centuries.
const AdminSetPlanMaxDays = 3650

// AdminSetPlan changes a subscription's plan through the service layer
// (admin override, no payment involved). It mirrors the payment activation
// flow: update the subscription row (plan, status, expiry, reminder state),
// materialize DB sync prerequisites via ApplyPlanToSubscription
// (pending_add/pending_update/pending_remove), then best-effort
// SyncSubscription to push changes to VPN panels. Cache is invalidated and
// metrics refreshed. Returns the updated subscription.
//
// days, when > 0, sets ExpiresAt = now + days. When 0, an existing future
// expiry is preserved; otherwise the subscription is given a fresh
// adminSetPlanDefaultDays window. Setting the free plan clears ExpiresAt
// (бессрочная), mirroring DowngradeToFreePlan.
func (s *SubscriptionService) AdminSetPlan(ctx context.Context, subscriptionID, planID uint, days int) (*database.Subscription, error) {
	if days > AdminSetPlanMaxDays {
		return nil, fmt.Errorf("admin set plan: days %d exceeds maximum %d", days, AdminSetPlanMaxDays)
	}

	sub, err := s.db.GetByID(ctx, subscriptionID)
	if err != nil {
		return nil, fmt.Errorf("admin set plan: load subscription: %w", err)
	}

	plan, err := s.db.GetPlanByID(ctx, planID)
	if err != nil {
		return nil, fmt.Errorf("admin set plan: load plan: %w", err)
	}

	// Снапшот «до» для аудита снимается до любых мутаций полей.
	before := database.SubscriptionAuditState(sub)

	now := time.Now().UTC()

	// Row-lock-tx вместо read-modify-write через UpdateSubscription: панельный
	// /setplan и ConfirmOrderPaidCAS пишут одни и те же поля (plan, expiry,
	// price), и полнострочный UPDATE по устаревшему снимку молча затирает
	// только что подтверждённую оплату. Атомарный метод берёт ту же блокировку
	// строки, что и платежи; поля оплаты (price/currency/product) он не трогает.
	var (
		expiry         *time.Time
		startedAt      *time.Time
		clearPaidState bool
	)

	if plan.Name == database.FreePlanName {
		// Free plan: clear expiry and paid state, mirroring DowngradeToFreePlan.
		// Leaving ProductID/PricePaidCents behind would keep the subscription
		// looking "paid" (renewal vs first-purchase detection in the payment
		// flow) while it is on the free tier.
		clearPaidState = true
	} else {
		switch {
		case days > 0:
			expiryValue := now.AddDate(0, 0, days)
			expiry = &expiryValue
		case sub.ExpiresAt == nil || !sub.ExpiresAt.After(now):
			expiryValue := now.AddDate(0, 0, adminSetPlanDefaultDays)
			expiry = &expiryValue
		default:
			expiry = sub.ExpiresAt
		}

		if sub.StartedAt != nil {
			startedAt = sub.StartedAt
		} else {
			started := now
			startedAt = &started
		}
	}

	updated, err := s.db.UpdateSubscriptionAdminPlan(ctx, database.UpdateSubscriptionAdminPlanParams{
		SubscriptionID: sub.ID,
		PlanID:         plan.ID,
		Status:         string(database.SubscriptionStatusActive),
		ExpiresAt:      expiry,
		StartedAt:      startedAt,
		ClearPaidState: clearPaidState,
	})
	if err != nil {
		return nil, fmt.Errorf("admin set plan: update subscription: %w", err)
	}

	// Reset the reminder bitmask so the expiry-reminder cycle restarts for the
	// new expiry — сделано внутри UpdateSubscriptionAdminPlan (reminders_sent=0).
	sub = updated

	s.logAudit(ctx, database.AuditPlanChanged(sub, before, days, adminTelegramIDFromCtx(ctx)))

	// DB-setup phase: structural prerequisites for the background worker. These
	// must fail loudly — the row is already committed and ApplyPlanToSubscription
	// is idempotent, so a retry converges.
	if s.syncService != nil {
		err = s.syncService.ApplyPlanToSubscription(ctx, sub.ID)
		if err != nil {
			return nil, fmt.Errorf("admin set plan: apply plan: %w", err)
		}

		// External-sync phase is best-effort: SyncPendingNodes retries on failure.
		err = s.syncService.SyncSubscription(ctx, sub.ID)
		if err != nil {
			logger.Warn("admin set plan: external sync failed; background will retry",
				zap.Uint("subscription_id", sub.ID),
				zap.Uint("plan_id", plan.ID),
				zap.Error(err))
		}
	}

	if s.invalidate != nil && sub.TelegramID > 0 {
		s.invalidate(sub.TelegramID)
	}
	if s.invalidateBySubID != nil && sub.SubscriptionID != "" {
		s.invalidateBySubID(sub.SubscriptionID)
	}

	s.RefreshActiveSubscriptionsMetric(ctx)

	return sub, nil
}

// deleteClientFromAllNodes removes the VPN subscription from all active nodes.
// It returns an aggregate error so cleanup keeps the DB row when an external
// deletion fails and the next scheduler run can retry it.
func (s *SubscriptionService) deleteClientFromAllNodes(ctx context.Context, provision vpn.SubscriptionProvision) error {
	var errs []error

	nodes, clients := s.nodeSnapshot()
	for _, node := range nodes {
		if !node.IsActive {
			continue
		}

		client, ok := clients.Provision(node.ID)
		if !ok {
			errs = append(errs, fmt.Errorf("delete client on node %d: VPN client is not configured", node.ID))
			continue
		}

		err := client.DeleteSubscription(ctx, provision)
		if err == nil || errors.Is(err, vpn.ErrSubscriptionNotFound) {
			continue
		}

		logger.Warn("failed to delete VPN subscription on node",
			zap.String("username", provision.Username),
			zap.Uint("node_id", node.ID),
			zap.Error(err))
		errs = append(errs, fmt.Errorf("delete client on node %d: %w", node.ID, err))
	}

	if len(errs) > 0 {
		return errors.Join(errs...)
	}

	return nil
}

// adminTelegramIDFromCtx извлекает Telegram-ID администратора из контекста.
// Ключ задаётся bot-слоем при обработке команды (AuditAdminIDKey); 0 = автор
// неизвестен (тесты, не-бот вызовы).
func adminTelegramIDFromCtx(ctx context.Context) int64 {
	if v, ok := ctx.Value(AuditAdminIDKey).(int64); ok {
		return v
	}

	return 0
}

// TrialCreateResult holds the outcome of a trial creation, including the
// generated identifiers and public subscription URL.
type TrialCreateResult struct {
	Subscription    *database.Subscription
	SubscriptionURL string
	SubID           string
	ClientID        string
}

// CreateTrial provisions a new anonymous trial subscription.
// It resolves the trial plan, picks the first trial node,
// creates a client on that node via XUI, and persists the subscription
// in the database with a negative telegram_id (unactivated).
func (s *SubscriptionService) CreateTrial(ctx context.Context, inviteCode string) (*TrialCreateResult, error) {
	subID, err := utils.GenerateSubID()
	if err != nil {
		return nil, fmt.Errorf("generate sub id: %w", err)
	}

	clientID, err := utils.GenerateUUID()
	if err != nil {
		return nil, fmt.Errorf("generate client id: %w", err)
	}

	trialPlan, err := s.db.GetPlanByName(ctx, database.TrialPlanName)
	if err != nil {
		return nil, fmt.Errorf("resolve trial plan: %w", err)
	}

	trafficBytes := trialPlan.TrafficLimit
	expiryTime := time.Now().UTC().Add(time.Duration(s.cfg.TrialDurationHours) * time.Hour)
	email := "trial_" + subID
	// Trials must not auto-renew. resetDays=0 disables the 3x-ui auto-renew,
	// which (reset>0 + expiryTime>0) would otherwise reset traffic and extend
	// expiry by SubscriptionResetDay every cycle, making the short trial expire.
	resetDays := 0

	trialNodes, err := s.trialNodes(ctx)
	if err != nil {
		return nil, err
	}

	node := trialNodes[0]

	_, clients := s.nodeSnapshot()
	client, ok := clients.Provision(node.ID)
	if !ok {
		return nil, fmt.Errorf("vpn client not found for trial node %d", node.ID)
	}
	// Trial provisioned on a 3x-ui-style node (email == client id). For
	// proxman/fetch nodes the CreateSubscription is a no-op, so the trial
	// still works there without a 3x-ui panel.
	provision := vpn.SubscriptionProvision{
		ClientID:     clientID,
		Username:     email,
		SubID:        subID,
		TrafficBytes: trafficBytes,
		ExpiryTime:   expiryTime,
		ResetDays:    resetDays,
	}

	err = client.CreateSubscription(ctx, provision)
	if err != nil {
		return nil, fmt.Errorf("add trial client on node %d: %w", node.ID, err)
	}

	sub, err := s.db.CreateTrialSubscription(ctx, inviteCode, subID, clientID, expiryTime)
	if err != nil {
		delErr := client.DeleteSubscription(ctx, provision)
		if delErr != nil {
			logger.Warn("failed to rollback trial client on node",
				zap.Uint("node_id", node.ID),
				zap.Error(delErr))
		}

		return nil, fmt.Errorf("create trial subscription: %w", err)
	}

	s.logAudit(ctx, database.AuditTrialCreated(sub))

	subURL := s.cfg.SubURL(subID)
	result := &TrialCreateResult{
		Subscription:    sub,
		SubscriptionURL: subURL,
		SubID:           subID,
		ClientID:        clientID,
	}

	s.RefreshActiveSubscriptionsMetric(ctx)

	return result, nil
}

// BindTrial binds a trial subscription to a Telegram user.
// The panel is updated before the DB binding is committed. If the DB bind
// fails (for example because another request won the race), the anonymous
// panel client is restored so the two systems do not diverge.
func (s *SubscriptionService) BindTrial(ctx context.Context, subscriptionID string, telegramID int64, username string) (*database.Subscription, error) {
	username = XUIEmail(username, telegramID)

	trial, err := s.db.GetTrialSubscriptionBySubID(ctx, subscriptionID)
	if err != nil {
		return nil, fmt.Errorf("load trial subscription: %w", err)
	}

	comment, err := referrerComment(ctx, s.db, trial)
	if err != nil {
		return nil, fmt.Errorf("resolve referrer comment: %w", err)
	}

	freePlan, err := s.db.GetPlanByName(ctx, database.FreePlanName)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve free plan: %w", err)
	}

	nodes, err := s.trialNodes(ctx)
	if err != nil {
		return nil, fmt.Errorf("load trial nodes: %w", err)
	}
	if len(nodes) == 0 {
		return nil, fmt.Errorf("no trial nodes configured")
	}

	node := nodes[0]

	_, clients := s.nodeSnapshot()
	client, ok := clients.Provision(node.ID)
	if !ok {
		return nil, fmt.Errorf("vpn client not found for trial node %d", node.ID)
	}

	currentEmail := "trial_" + subscriptionID
	boundEmail := XUIEmail(username, telegramID)
	boundProvision := vpn.SubscriptionProvision{
		ClientID:     trial.ClientID,
		CurrentEmail: currentEmail,
		Username:     boundEmail,
		SubID:        trial.SubscriptionID,
		TrafficBytes: freePlan.TrafficLimit,
		ExpiryTime:   time.UnixMilli(0),
		ResetDays:    0,
		TgID:         telegramID,
		Comment:      comment,
	}

	// Snapshot the trial's panel state (traffic limit and expiry) BEFORE the
	// bind update. If the DB bind fails, the rollback must restore the
	// anonymous trial client exactly as it was, not zero out its traffic and
	// expiry on the panel.
	trialPlan, err := s.db.GetPlanByName(ctx, database.TrialPlanName)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve trial plan: %w", err)
	}
	trialTrafficBytes := trialPlan.TrafficLimit
	var trialExpiresAt time.Time
	if trial.ExpiresAt != nil {
		trialExpiresAt = *trial.ExpiresAt
	}

	err = client.UpdateSubscription(ctx, boundProvision)
	if err != nil {
		return nil, fmt.Errorf("update trial client on node %d: %w", node.ID, err)
	}

	sub, err := s.db.BindTrialSubscription(ctx, subscriptionID, telegramID, username)
	if err != nil {
		// Do not roll back blindly: another concurrent binder may have won
		// the DB race after this request updated the panel. Roll back only if
		// the row is still an unbound trial; an infrastructure lookup error is
		// treated conservatively as "do not undo another user's binding".
		stillTrial, checkErr := s.db.GetTrialSubscriptionBySubID(ctx, subscriptionID)
		if checkErr == nil && stillTrial.TelegramID < 0 {
			rollback := vpn.SubscriptionProvision{
				ClientID:     trial.ClientID,
				CurrentEmail: boundEmail,
				Username:     currentEmail,
				SubID:        trial.SubscriptionID,
				TrafficBytes: trialTrafficBytes,
				ExpiryTime:   trialExpiresAt,
				ResetDays:    0,
				Comment:      comment,
			}
			rollbackErr := client.UpdateSubscription(ctx, rollback)
			if rollbackErr != nil {
				logger.Warn("failed to roll back trial client after DB bind failure",
					zap.Uint("node_id", node.ID),
					zap.String("subscription_id", subscriptionID),
					zap.Error(rollbackErr))
			}
		} else if checkErr != nil {
			logger.Warn("could not verify trial state after DB bind failure; leaving panel update intact",
				zap.String("subscription_id", subscriptionID),
				zap.Error(checkErr))
		}

		return nil, fmt.Errorf("bind trial subscription: %w", err)
	}

	if s.invalidateBySubID != nil {
		s.invalidateBySubID(subscriptionID)
	}
	s.logAudit(ctx, database.AuditTrialBound(sub))
	s.RefreshActiveSubscriptionsMetric(ctx)

	return sub, nil
}

// referrerCommentDB is the narrow seam referrerComment reads through.
type referrerCommentDB interface {
	GetByTelegramID(ctx context.Context, telegramID int64) (*database.Subscription, error)
	GetInviteByCode(ctx context.Context, code string) (*database.Invite, error)
}

// referrerComment returns the panel comment "from: @<username>" for a
// subscription created through an invite code. Missing referral records are
// expected after legacy cleanup and produce an empty comment; all other errors
// are returned so callers do not overwrite a panel comment with empty data.
func referrerComment(ctx context.Context, db referrerCommentDB, sub *database.Subscription) (string, error) {
	if sub.InviteCode == nil {
		return "", nil
	}

	invite, err := db.GetInviteByCode(ctx, *sub.InviteCode)
	if err != nil {
		if errors.Is(err, database.ErrInviteNotFound) {
			return "", nil
		}

		return "", fmt.Errorf("load invite by code: %w", err)
	}

	referrerSub, err := db.GetByTelegramID(ctx, invite.ReferrerTGID)
	if err != nil {
		if errors.Is(err, database.ErrSubscriptionNotFound) {
			return "", nil
		}

		return "", fmt.Errorf("load referrer subscription: %w", err)
	}

	return fmt.Sprintf("from: @%s", referrerSub.Username), nil
}

// RefreshActiveSubscriptionsMetric updates active, premium, and trial subscription gauges.
func (s *SubscriptionService) RefreshActiveSubscriptionsMetric(ctx context.Context) {
	count, err := s.db.CountActiveSubscriptions(ctx)

	if err != nil {
		logger.Warn("failed to refresh active subscriptions metric", zap.Error(err))
	} else {
		metrics.ActiveSubscriptions.Set(float64(count))
	}

	premiumCount, err := s.db.CountPremiumSubscriptions(ctx)
	if err != nil {
		logger.Warn("failed to refresh premium subscriptions metric", zap.Error(err))
	} else {
		metrics.PremiumSubscriptions.Set(float64(premiumCount))
	}

	freeCount, err := s.db.CountFreeSubscriptions(ctx)
	if err != nil {
		logger.Warn("failed to refresh free subscriptions metric", zap.Error(err))
	} else {
		metrics.FreeSubscriptions.Set(float64(freeCount))
	}

	trialCount, err := s.db.CountTrialSubscriptions(ctx)
	if err != nil {
		logger.Warn("failed to refresh trial subscriptions metric", zap.Error(err))
	} else {
		metrics.TrialSubscriptions.Set(float64(trialCount))
	}
}

// SetInvalidateFunc sets the cache invalidation callback.
func (s *SubscriptionService) SetInvalidateFunc(fn func(telegramID int64)) {
	s.invalidate = fn
}

// InvalidateSubscription clears cached subscription data for the given Telegram ID.
// It is safe to call from any goroutine.
func (s *SubscriptionService) InvalidateSubscription(ctx context.Context, telegramID int64) {
	if s.invalidate != nil {
		s.invalidate(telegramID)
	}
}

// SetInvalidateBySubIDFunc sets the cache invalidation callback keyed by subscription ID.
// Used for trial and other subscriptions where TelegramID may be unavailable.
func (s *SubscriptionService) SetInvalidateBySubIDFunc(fn func(subID string)) {
	s.invalidateBySubID = fn
}

// InvalidateBySubID clears cached subscription data for the given subscription ID.
// It is safe to call from any goroutine.
func (s *SubscriptionService) InvalidateBySubID(ctx context.Context, subID string) {
	if s.invalidateBySubID != nil {
		s.invalidateBySubID(subID)
	}
}

// ReconcileOrphanedClients scans all active subscriptions and REVOKES (not
// deletes — subscriptions are never physically removed except via admin /del)
// those that are no longer provisioned on any VPN node.
//
// It uses the subscription_nodes table — the source of truth for node
// provisioning — instead of querying each node's panel directly. This works for
// every node type (3x-ui, proxman, fetch) and fixes the previous bug where
// subscriptions on proxman/fetch nodes were falsely deleted because the legacy
// read registry only covered 3x-ui nodes.
//
// A subscription is orphaned when it has subscription_nodes rows but none are in
// a live state (active/pending_add/pending_update) — i.e. every binding is
// pending_remove (deprovisioning did not complete in the delete flow). Such a
// subscription would otherwise stay "active" forever while its VPN clients are
// already gone; revoking it makes the subserver return 404 and excludes it from
// broadcasts and metrics.
//
// Subscriptions without any subscription_nodes (trial subscriptions, which are
// cleaned up by their own expiry-based mechanism, or brand-new subscriptions
// still being provisioned) are left untouched to avoid races and to keep the
// trial lifecycle separate from node-level orphan cleanup.
//
// This is a best-effort background cleanup; errors are logged but do not stop the scan.
func (s *SubscriptionService) ReconcileOrphanedClients(ctx context.Context) (int, error) {
	start := time.Now()

	rows, err := s.db.GetAllSubscriptions(ctx)
	if err != nil {
		return 0, fmt.Errorf("failed to fetch subscriptions: %w", err)
	}

	activeSubs := make([]database.Subscription, 0, len(rows))
	for _, sub := range rows {
		if sub.Status == string(database.SubscriptionStatusActive) {
			activeSubs = append(activeSubs, sub)
		}
	}

	revoked := 0

	for _, sub := range activeSubs {
		subNodes, nodeErr := s.db.GetBySubscriptionID(ctx, sub.ID)
		if nodeErr != nil {
			logger.Warn("failed to load subscription nodes for orphan reconciliation",
				zap.Uint("subscription_id", sub.ID),
				zap.Error(nodeErr))

			continue
		}

		// No node bindings: trials are handled by their own lifecycle, but a
		// normal active subscription may have lost its queue after a transient
		// DB error during creation. Recreate pending_add rows so the next sync
		// pass can recover it instead of leaving active access with no nodes.
		if len(subNodes) == 0 {
			plan, planErr := s.db.GetPlanByID(ctx, sub.PlanID)
			if planErr != nil {
				logger.Warn("failed to load plan for node queue recovery",
					zap.Uint("subscription_id", sub.ID),
					zap.Error(planErr))
				continue
			}

			if plan.Name == database.TrialPlanName {
				continue
			}

			queueErr := s.ensureSubscriptionNodes(ctx, &sub)
			if queueErr != nil {
				logger.Warn("failed to recreate missing subscription node queue",
					zap.Uint("subscription_id", sub.ID),
					zap.Error(queueErr))
			} else {
				logger.Info("recreated missing subscription node queue",
					zap.Uint("subscription_id", sub.ID))
			}

			continue
		}

		hasLiveNode := false

		for _, sn := range subNodes {
			if sn.Status == database.SyncStatusActive ||
				sn.Status == database.SyncStatusPendingAdd ||
				sn.Status == database.SyncStatusPendingUpdate {
				hasLiveNode = true
				break
			}
		}

		if hasLiveNode {
			continue
		}

		// Every node binding is pending_remove (or an unexpected state):
		// the subscription is fully deprovisioned but the DB row remains.
		// Policy: never delete — revoke instead (subserver then serves 404).
		sub.Status = string(database.SubscriptionStatusRevoked)

		updateErr := s.db.UpdateSubscription(ctx, &sub)
		if updateErr != nil {
			logger.Warn("failed to revoke orphaned subscription",
				zap.Error(updateErr),
				zap.Uint("id", sub.ID),
				zap.Int64("telegram_id", sub.TelegramID),
				zap.String("subscription_id", sub.SubscriptionID))
		} else {
			revoked++

			s.logAudit(ctx, database.AuditSubscriptionRevoked(&sub, "orphaned: no live node bindings"))

			logger.Info("revoked orphaned subscription (no live node bindings)",
				zap.Uint("id", sub.ID),
				zap.Int64("telegram_id", sub.TelegramID),
				zap.String("username", sub.Username), zap.String("subscription_id", sub.SubscriptionID))

			if s.invalidate != nil && sub.TelegramID > 0 {
				s.invalidate(sub.TelegramID)
			}

			if s.invalidateBySubID != nil && sub.SubscriptionID != "" {
				s.invalidateBySubID(sub.SubscriptionID)
			}

			metrics.OrphanedClientsRevokedTotal.Inc()
		}

		if ctx.Err() != nil {
			return revoked, ctx.Err()
		}
	}

	s.RefreshActiveSubscriptionsMetric(ctx)

	// Сводка за прогон — только если были ревокии: нулевое событие каждый
	// прогон превратило бы журнал в шум (тот же принцип, что у трафик-сканов).
	if revoked > 0 {
		s.logAudit(ctx, database.AuditOrphanedClientsRevoked(revoked))
	}

	metrics.ReconcileOrphanedDuration.Observe(time.Since(start).Seconds())

	return revoked, nil
}

// CleanupExpiredTrials claims expired anonymous trials, deprovisions their
// external clients, and deletes the DB row only after deprovision succeeds.
// A failed external operation leaves the claimed row for the next retry.
func (s *SubscriptionService) CleanupExpiredTrials(ctx context.Context) (int64, error) {
	subs, err := s.db.ClaimExpiredTrials(ctx, s.cfg.TrialDurationHours)
	if err != nil {
		return 0, err
	}

	var successCount int64
	var errs []error

	for _, sub := range subs {
		if sub.SubscriptionID == "" {
			continue
		}

		deprovisionErr := s.deleteClientFromAllNodes(ctx, vpn.SubscriptionProvision{
			ClientID: sub.ClientID,
			Username: "trial_" + sub.SubscriptionID,
			SubID:    sub.SubscriptionID,
		})
		if deprovisionErr != nil {
			errs = append(errs, fmt.Errorf("cleanup trial %s: %w", sub.SubscriptionID, deprovisionErr))
			continue
		}

		err = s.db.DeleteClaimedTrial(ctx, sub.ID)
		if err != nil {
			errs = append(errs, fmt.Errorf("delete cleaned trial %s: %w", sub.SubscriptionID, err))
			continue
		}

		successCount++
		if s.invalidateBySubID != nil {
			s.invalidateBySubID(sub.SubscriptionID)
		}
	}

	if len(errs) > 0 {
		return successCount, errors.Join(errs...)
	}

	return successCount, nil
}

// GetOrCreateSubscription returns an existing subscription or creates a new free-plan one with sync.
func (s *SubscriptionService) GetOrCreateSubscription(ctx context.Context, telegramID int64, username, inviteCode string) (*database.Subscription, error) {
	username = XUIEmail(username, telegramID)

	existing, err := s.db.GetByTelegramID(ctx, telegramID)
	if err == nil {
		err = s.ensureSubscriptionNodes(ctx, existing)
		if err != nil {
			return nil, fmt.Errorf("repair subscription nodes: %w", err)
		}

		return existing, nil
	}

	if !errors.Is(err, database.ErrSubscriptionNotFound) && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, fmt.Errorf("lookup subscription: %w", err)
	}
	// No active subscription. If a non-active one exists (e.g. left "revoked"
	// after a partially-failed delete), reanimate it instead of inserting a
	// duplicate row that would violate telegram_id uniqueness.
	existingAny, anyErr := s.db.GetAnyByTelegramID(ctx, telegramID)
	if anyErr == nil {
		return s.reanimateRevokedSubscription(ctx, existingAny, inviteCode)
	}

	if !errors.Is(anyErr, database.ErrSubscriptionNotFound) && !errors.Is(anyErr, gorm.ErrRecordNotFound) {
		return nil, fmt.Errorf("lookup subscription (any status): %w", anyErr)
	}

	freePlan, err := s.db.GetPlanByName(ctx, database.FreePlanName)
	if err != nil {
		return nil, fmt.Errorf("resolve free plan: %w", err)
	}

	clientID, err := utils.GenerateUUID()
	if err != nil {
		return nil, fmt.Errorf("generate client id: %w", err)
	}

	subID, err := utils.GenerateSubID()
	if err != nil {
		return nil, fmt.Errorf("generate sub id: %w", err)
	}

	sub := &database.Subscription{
		TelegramID:     telegramID,
		Username:       username,
		ClientID:       clientID,
		SubscriptionID: subID,
		PlanID:         freePlan.ID,
		Status:         string(database.SubscriptionStatusActive),
	}

	err = s.db.CreateSubscription(ctx, sub, inviteCode)
	if err != nil {
		return nil, fmt.Errorf("create subscription: %w", err)
	}

	err = s.ensureSubscriptionNodes(ctx, sub)
	if err != nil {
		return nil, fmt.Errorf("ensure subscription nodes: %w", err)
	}

	// Дублирует логику Create — обе точки обязаны писать subscription_created,
	// чтобы таймлайн не зависел от того, каким из двух путей создана подписка.
	s.logAudit(ctx, database.AuditSubscriptionCreated(sub, inviteCode))

	metrics.SubscriptionCreatesTotal.Inc()

	s.RefreshActiveSubscriptionsMetric(ctx)

	return sub, nil
}

// ensureSubscriptionNodes creates pending_add records for plan nodes missing from subscription_nodes, then triggers sync.
// This is the single entry point for provisioning VPN node access when a subscription is created or changed.
func (s *SubscriptionService) ensureSubscriptionNodes(ctx context.Context, sub *database.Subscription) error {
	if sub == nil {
		return fmt.Errorf("nil subscription")
	}

	nodes, err := s.db.GetNodesByPlanID(ctx, sub.PlanID)
	if err != nil {
		return fmt.Errorf("load plan nodes: %w", err)
	}

	existing, err := s.db.GetBySubscriptionID(ctx, sub.ID)
	if err != nil {
		return fmt.Errorf("load subscription nodes: %w", err)
	}

	existingByNodeID := make(map[uint]database.SubscriptionNode, len(existing))
	for _, sn := range existing {
		existingByNodeID[sn.NodeID] = sn
	}

	createdAny := false

	for _, node := range nodes {
		if !node.IsActive {
			continue
		}

		if _, ok := existingByNodeID[node.ID]; ok {
			continue
		}

		err = s.db.UpsertSubscriptionNode(ctx, &database.SubscriptionNode{
			SubscriptionID: sub.ID,
			NodeID:         node.ID,
			Status:         database.SyncStatusPendingAdd,
		})
		if err != nil {
			return fmt.Errorf("upsert subscription node %d: %w", node.ID, err)
		}

		createdAny = true
	}

	if createdAny && s.syncService != nil {
		syncErr := s.syncService.SyncSubscription(ctx, sub.ID)
		if syncErr != nil {
			logger.Warn("initial sync failed for subscription",
				zap.Uint("subscription_id", sub.ID),
				zap.Error(syncErr))
		}
	}

	return nil
}

type expiryRepository interface {
	ExpireSubscriptionWithPlanCAS(ctx context.Context, subscriptionID, planID uint, applyPlan database.ExpireSubscriptionPlanInTxFn) error
}

// ExpireSubscription downgrades the subscription to the Free plan and syncs node removals.
func (s *SubscriptionService) ExpireSubscription(ctx context.Context, subscriptionID uint) error {
	sub, err := s.db.GetByID(ctx, subscriptionID)
	if err != nil {
		return fmt.Errorf("get subscription: %w", err)
	}

	freePlan, err := s.db.GetPlanByName(ctx, database.FreePlanName)
	if err != nil {
		return fmt.Errorf("resolve free plan: %w", err)
	}

	if repo, ok := s.db.(expiryRepository); ok && s.syncService != nil {
		err = repo.ExpireSubscriptionWithPlanCAS(ctx, sub.ID, freePlan.ID, func(ctx context.Context, tx *gorm.DB, subscriptionID, planID uint) error {
			return s.syncService.ApplyPlanToSubscriptionInTx(ctx, tx, subscriptionID, planID)
		})
		if err != nil {
			return fmt.Errorf("expire subscription: %w", err)
		}
	} else {
		err = s.db.ExpireSubscription(ctx, sub.ID, freePlan.ID)
		if err != nil {
			return fmt.Errorf("expire subscription: %w", err)
		}
	}

	s.logAudit(ctx, database.AuditSubscriptionExpired(sub))
	s.logAudit(ctx, database.AuditDowngradedToFree(sub, "expiry"))

	if s.invalidateBySubID != nil && sub.SubscriptionID != "" {
		s.invalidateBySubID(sub.SubscriptionID)
	}

	if s.syncService != nil {
		if _, atomicPath := s.db.(expiryRepository); !atomicPath {
			err = s.syncService.ApplyPlanToSubscription(ctx, sub.ID)
			if err != nil {
				return fmt.Errorf("expire subscription: apply plan: %w", err)
			}
		}

		err = s.syncService.SyncSubscription(ctx, sub.ID)
		if err != nil {
			logger.Warn("sync subscription failed (will retry)", zap.Error(err))
		}
	}

	return nil
}
