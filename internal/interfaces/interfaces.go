// Package interfaces defines narrow dependency-injection contracts for the application.
package interfaces

import (
	"context"
	"time"

	"github.com/kereal/rs8kvn_bot/internal/database"
	"github.com/kereal/rs8kvn_bot/internal/xui"

	tgbotapi "github.com/go-telegram-bot-api/telegram-bot-api/v5"
)

var _ DatabaseService = (*database.Service)(nil)
var _ XUIClient = (*xui.Client)(nil)
var _ WebRepository = (*database.Service)(nil)

// SubscriptionNodeCRUD provides basic CRUD operations for subscription nodes.
type SubscriptionNodeCRUD interface {
	GetBySubscriptionID(ctx context.Context, subscriptionID uint) ([]database.SubscriptionNode, error)
	CreateSubscriptionNode(ctx context.Context, sn *database.SubscriptionNode) error
	UpsertSubscriptionNode(ctx context.Context, sn *database.SubscriptionNode) error
	DeleteSubscriptionNode(ctx context.Context, subID, nodeID uint) error
	DeleteSubscriptionNodesBySubscriptionID(ctx context.Context, subID uint) error
	MarkActiveNodesPendingUpdate(ctx context.Context, subID uint, targetNodeIDs []uint) error
}

// SubscriptionNodeStatus manages sync status and retry logic for subscription nodes.
type SubscriptionNodeStatus interface {
	UpdateSubscriptionNodeStatus(ctx context.Context, subID, nodeID uint, status database.SyncStatus) error
	UpdateRetry(ctx context.Context, subID, nodeID uint, retryCount int, retryAt *time.Time, lastErr *string) error
}

// SubscriptionNodeQueries retrieves subscription nodes by various criteria.
type SubscriptionNodeQueries interface {
	GetPendingSync(ctx context.Context) ([]database.SubscriptionNode, error)
	GetPendingBySubscriptionID(ctx context.Context, subscriptionID uint) ([]database.SubscriptionNode, error)
}

// SubscriptionNodeRepository combines all subscription node interfaces.
type SubscriptionNodeRepository interface {
	SubscriptionNodeCRUD
	SubscriptionNodeStatus
	SubscriptionNodeQueries
}

// SubscriptionCRUD provides basic CRUD operations for subscriptions.
// DeleteSubscriptionByID is the only physical deletion (admin /del); all other
// lifecycle changes are status updates via UpdateSubscription.
type SubscriptionCRUD interface {
	CreateSubscription(ctx context.Context, sub *database.Subscription, inviteCode string) error
	UpdateSubscription(ctx context.Context, sub *database.Subscription) error
	// MarkSubscriptionRevokedCAS — атомарный переход в revoked только из
	// не-revoked/canceled состояния (защита от гонки с оплатой).
	MarkSubscriptionRevokedCAS(ctx context.Context, id uint) (bool, error)
	DeleteSubscriptionByID(ctx context.Context, id uint) (*database.Subscription, error)
}

// SubscriptionQueries retrieves subscriptions by various criteria.
type SubscriptionQueries interface {
	GetByTelegramID(ctx context.Context, telegramID int64) (*database.Subscription, error)
	GetAnyByTelegramID(ctx context.Context, telegramID int64) (*database.Subscription, error)
	GetByID(ctx context.Context, id uint) (*database.Subscription, error)
	GetLatestSubscriptions(ctx context.Context, limit int) ([]database.Subscription, error)
	GetAllSubscriptions(ctx context.Context) ([]database.Subscription, error)
	GetWithPlanAndNodes(ctx context.Context, subscriptionID string) (*database.SubscriptionFull, error)
	// GetActiveSubscriptionsWithTrafficLimit returns active subscriptions whose
	// plan has a non-zero traffic limit, together with that limit (in bytes).
	GetActiveSubscriptionsWithTrafficLimit(ctx context.Context) ([]database.SubscriptionTrafficTarget, error)
}

// SubscriptionCounts retrieves subscription statistics.
type SubscriptionCounts interface {
	CountAllSubscriptions(ctx context.Context) (int64, error)
	CountActiveSubscriptions(ctx context.Context) (int64, error)
	CountPremiumSubscriptions(ctx context.Context) (int64, error)
	CountFreeSubscriptions(ctx context.Context) (int64, error)
	CountTrialSubscriptions(ctx context.Context) (int64, error)
	GetTelegramIDByUsername(ctx context.Context, username string) (int64, error)
	GetTelegramIDsBatch(ctx context.Context, offset, limit int) ([]int64, error)
	GetTotalTelegramIDCount(ctx context.Context) (int64, error)
	GetFilteredTelegramIDCount(ctx context.Context, filter database.BroadcastFilter) (int64, error)
}

// SubscriptionStatus manages subscription lifecycle operations.
type SubscriptionStatus interface {
	GetSubscriptionStatus(ctx context.Context, subscriptionID string) (string, time.Time, error)
	ExpireSubscription(ctx context.Context, id uint, freePlanID uint) error
	GetExpiredPaidSubscriptions(ctx context.Context, now time.Time) ([]database.Subscription, error)
}

// SubscriptionJSONFields updates JSON-encoded fields on subscriptions.
type SubscriptionJSONFields interface {
	UpdateDevices(ctx context.Context, id uint, devicesJSON string) error
	UpdateIPs(ctx context.Context, id uint, ipsJSON string) error
}

// SubscriptionReminderBits is the atomic claim/release reminder workflow.
type SubscriptionReminderBits interface {
	ClaimReminder(ctx context.Context, id uint, bit int, expiresAt time.Time) (bool, error)
	ReleaseReminder(ctx context.Context, id uint, bit int, expiresAt time.Time) error
}

// SubscriptionReminderRepository provides the atomic reminder workflow and expiry query.
type SubscriptionReminderRepository interface {
	SubscriptionReminderBits
	GetSubscriptionsExpiringInRange(ctx context.Context, from, to time.Time) ([]database.Subscription, error)
}

// SubscriptionReminderWindow identifies one expiry reminder touch.
type SubscriptionReminderWindow struct {
	Name     string
	Bit      int
	LeadTime time.Duration
}

// SubscriptionReminderService is the narrow contract the reminder worker needs
// from the subscription service.
type SubscriptionReminderService interface {
	SendExpiryReminder(ctx context.Context, sub *database.Subscription, window SubscriptionReminderWindow) error
}

// TrafficReminderRepository provides the atomic claim/release workflow for
// traffic-based notifications (90% warning, quota exhausted, reset+reenable).
// Bits are stored in subscriptions.traffic_reminders_sent.
type TrafficReminderRepository interface {
	ClaimTrafficReminder(ctx context.Context, id uint, bit int) (bool, error)
	ReleaseTrafficReminder(ctx context.Context, id uint, bit int) error
}

// SubscriptionTrafficRepository supplies the traffic worker with the set of
// active subscriptions that enforce a traffic quota.
type SubscriptionTrafficRepository interface {
	GetActiveSubscriptionsWithTrafficLimit(ctx context.Context) ([]database.SubscriptionTrafficTarget, error)
}

// SubscriptionTrafficService is the narrow contract the traffic workers need
// from the subscription service: it inspects live traffic, sends notifications,
// and re-enables clients whose traffic was exhausted but has since been reset.
type SubscriptionTrafficService interface {
	ProcessTrafficNotifications(ctx context.Context, sub *database.Subscription) error
	ProcessTrafficReset(ctx context.Context, sub *database.Subscription) error
}

// SubscriptionLastRequest updates the last_request timestamp on subscriptions.
type SubscriptionLastRequest interface {
	UpdateLastRequest(ctx context.Context, subscriptionID string) error
}

// SubscriptionLookup provides methods for external subscription ID lookups.
type SubscriptionLookup interface {
	GetReferralCount(ctx context.Context, referrerTGID int64) (int64, error)
}

// SubscriptionRepository combines all subscription interfaces.
type SubscriptionRepository interface {
	SubscriptionCRUD
	SubscriptionQueries
	SubscriptionCounts
	SubscriptionStatus
	SubscriptionJSONFields
	SubscriptionReminderRepository
	TrafficReminderRepository
	SubscriptionLastRequest
	SubscriptionLookup
}

// TrialRepository provides operations for trial subscriptions.
type TrialRepository interface {
	CreateTrialSubscription(ctx context.Context, inviteCode, subscriptionID, clientID string, expiryTime time.Time) (*database.Subscription, error)
	GetTrialSubscriptionBySubID(ctx context.Context, subscriptionID string) (*database.Subscription, error)
	BindTrialSubscription(ctx context.Context, subscriptionID string, telegramID int64, username string) (*database.Subscription, error)
	CountTrialRequestsByIPLastHour(ctx context.Context, ip string) (int, error)
	CreateTrialRequest(ctx context.Context, ip string) error
	CleanupExpiredTrials(ctx context.Context, hours int) ([]database.Subscription, error)
	ClaimExpiredTrials(ctx context.Context, hours int) ([]database.Subscription, error)
	DeleteClaimedTrial(ctx context.Context, id uint) error
}

// NodeRepository provides node and plan-node lookup operations.
type NodeRepository interface {
	ListNodes(ctx context.Context) ([]database.Node, error)
	GetNodesByPlanName(ctx context.Context, planName string) ([]database.Node, error)
	GetNodesByPlanID(ctx context.Context, planID uint) ([]database.Node, error)
	GetNodeByID(ctx context.Context, id uint) (*database.Node, error)
	ListEnabled(ctx context.Context) ([]database.Node, error)
}

// InviteRepository provides referral invite and referral-count operations.
type InviteRepository interface {
	GetOrCreateInvite(ctx context.Context, referrerTGID int64, code string) (*database.Invite, error)
	GetInviteByReferrer(ctx context.Context, referrerTGID int64) (*database.Invite, error)
	GetInviteByCode(ctx context.Context, code string) (*database.Invite, error)
	GetReferralCount(ctx context.Context, referrerTGID int64) (int64, error)
	GetAllReferralCounts(ctx context.Context) (map[int64]int64, error)
}

// PlanRepository provides plan lookup operations.
type PlanRepository interface {
	GetPlanByName(ctx context.Context, name string) (*database.Plan, error)
	GetPlanByID(ctx context.Context, id uint) (*database.Plan, error)
}

// ProductRepository provides product listing, lookup, and guarded update operations.
type ProductRepository interface {
	ListActiveProducts(ctx context.Context) ([]database.Product, error)
	GetProductByID(ctx context.Context, id uint) (*database.Product, error)
	UpdateProductGuarded(ctx context.Context, product *database.Product) error
}

// OrderRepository provides order lifecycle and payment-intent operations.
type OrderRepository interface {
	GetOrderByID(ctx context.Context, id uint) (*database.Order, error)
	GetOrderByProviderPaymentID(ctx context.Context, provider string, providerPaymentID string) (*database.Order, error)
	// HasOrdersByProvider — стартовая проверка: нужен ли платёжный Telegram-инстанс
	// (Stars) для возвратов по заказам провайдера.
	HasOrdersByProvider(ctx context.Context, provider string) (bool, error)
	FindPendingPaymentOrder(ctx context.Context, subscriptionID, productID uint, provider string, now time.Time) (*database.Order, error)
	FindOrCreatePendingPaymentOrder(ctx context.Context, subscriptionID, productID uint, provider string, amountCents int64, currency string, paymentExpiresAt *time.Time, now time.Time) (*database.Order, bool, error)
	MarkPaymentCreationUncertain(ctx context.Context, orderID uint, uncertain bool) (bool, error)
	SavePaymentDetails(ctx context.Context, orderID uint, providerPaymentID string, paymentURL string, paymentExpiresAt time.Time) error
	// AttachProviderPaymentID привязывает id провайдера к заказу, у которого его
	// ещё нет (callback обогнал сохранение деталей).
	AttachProviderPaymentID(ctx context.Context, orderID uint, provider string, providerPaymentID string) (bool, error)
	// Реконсиляция зависших pending-заказов воркером.
	GetStalePendingOrdersAfterID(ctx context.Context, before time.Time, afterID uint, limit int) ([]database.Order, error)
	ExpirePendingOrder(ctx context.Context, orderID uint) (bool, error)
	SaveOrderPaymentAmounts(ctx context.Context, orderID uint, callbackAmountCents int64, providerFeeCents *int64) error
	GetPaidOrdersWithoutProviderFeeAfterID(ctx context.Context, afterID uint, limit int) ([]database.Order, error)
	ConfirmOrderPaidCAS(ctx context.Context, p database.ConfirmPaidOrderParams) (bool, error)
	CancelOrderCAS(ctx context.Context, provider string, providerPaymentID string, fromStatuses []database.OrderStatus) (bool, error)
	CancelPaidOrderAndDowngradeCAS(ctx context.Context, p database.CancelPaidOrderParams) (*database.ChargebackResult, error)
}

// BroadcastRepository provides CRUD for broadcast cards
// (название, текст, статус, даты, счётчики, JSON-отчёт).
type BroadcastRepository interface {
	CreateBroadcast(ctx context.Context, b *database.Broadcast) error
	GetBroadcast(ctx context.Context, id uint) (*database.Broadcast, error)
	ListBroadcasts(ctx context.Context, limit int) ([]database.Broadcast, error)
	UpdateBroadcast(ctx context.Context, b *database.Broadcast) error
	SnapshotBroadcastRecipients(ctx context.Context, broadcastID uint, filter database.BroadcastFilter) (int64, error)
	ClaimBroadcast(ctx context.Context, id uint, now time.Time) (bool, error)
	CancelBroadcast(ctx context.Context, id uint, now time.Time) (bool, error)
	GetRunnableBroadcasts(ctx context.Context, now time.Time) ([]database.Broadcast, error)
	RecoverStaleBroadcastRecipients(ctx context.Context, broadcastID uint, before time.Time) error
	ClaimBroadcastRecipients(ctx context.Context, broadcastID uint, now time.Time, limit int) ([]database.BroadcastRecipient, error)
	FinishBroadcastRecipient(ctx context.Context, broadcastID uint, id uint, expectedAttempts int, status database.BroadcastRecipientStatus, lastError string, now time.Time) error
	UpdateBroadcastRecipientProgress(ctx context.Context, broadcastID uint, id uint, expectedAttempts int, nextChunk int, now time.Time) error
	ResetBroadcastFailedRecipients(ctx context.Context, id uint, now time.Time) error
	GetBroadcastRecipientsStats(ctx context.Context, broadcastID uint) (total, sent, blocked, unreachable, failed int64, report database.BroadcastDeliveryReport, err error)
}

// DatabaseService is the composed persistence contract for the composition
// root (cmd/bot). Business modules depend on the narrow per-consumer seams
// below (ADR-0001); lifecycle (Ping/Close) and pool inspection stay on the
// concrete *database.Service the root already holds.
type DatabaseService interface {
	SubscriptionNodeRepository
	SubscriptionRepository
	TrialRepository
	InviteRepository
	NodeRepository
	PlanRepository
	ProductRepository
	OrderRepository
	BroadcastRepository
	AuditLogWriter
}

// SubscriptionStore is the persistence seam of service.SubscriptionService:
// the subscription/trial/invite/plan/product/node operations it performs plus
// the reminder claim/release bits it drives through its reminder and traffic
// repos and the broadcast stats its deactivation report reads.
type SubscriptionStore interface {
	CreateSubscription(ctx context.Context, sub *database.Subscription, inviteCode string) error
	UpdateSubscription(ctx context.Context, sub *database.Subscription) error
	// UpdateSubscriptionAdminPlan — атомарная запись полей AdminSetPlan под
	// row-lock транзакции (см. database.UpdateSubscriptionAdminPlan): панельный
	// сетплан не затирает поля оплаты конкурентного ConfirmOrderPaidCAS.
	UpdateSubscriptionAdminPlan(ctx context.Context, p database.UpdateSubscriptionAdminPlanParams) (*database.Subscription, error)
	MarkSubscriptionRevokedCAS(ctx context.Context, id uint) (bool, error)
	DeleteSubscriptionByID(ctx context.Context, id uint) (*database.Subscription, error)
	GetByTelegramID(ctx context.Context, telegramID int64) (*database.Subscription, error)
	GetAnyByTelegramID(ctx context.Context, telegramID int64) (*database.Subscription, error)
	GetByID(ctx context.Context, id uint) (*database.Subscription, error)
	GetAllSubscriptions(ctx context.Context) ([]database.Subscription, error)
	GetBySubscriptionID(ctx context.Context, subscriptionID uint) ([]database.SubscriptionNode, error)
	// GetActiveByNodeID feeds the node detail page live read (SetNodeLiveSource).
	GetActiveByNodeID(ctx context.Context, nodeID uint) ([]database.SubscriptionNode, error)
	CountActiveSubscriptions(ctx context.Context) (int64, error)
	CountPremiumSubscriptions(ctx context.Context) (int64, error)
	CountFreeSubscriptions(ctx context.Context) (int64, error)
	CountTrialSubscriptions(ctx context.Context) (int64, error)
	ExpireSubscription(ctx context.Context, id uint, freePlanID uint) error
	GetInviteByCode(ctx context.Context, code string) (*database.Invite, error)
	CreateTrialSubscription(ctx context.Context, inviteCode, subscriptionID, clientID string, expiryTime time.Time) (*database.Subscription, error)
	GetTrialSubscriptionBySubID(ctx context.Context, subscriptionID string) (*database.Subscription, error)
	BindTrialSubscription(ctx context.Context, subscriptionID string, telegramID int64, username string) (*database.Subscription, error)
	ClaimExpiredTrials(ctx context.Context, hours int) ([]database.Subscription, error)
	DeleteClaimedTrial(ctx context.Context, id uint) error
	GetNodesByPlanID(ctx context.Context, planID uint) ([]database.Node, error)
	GetNodesByPlanName(ctx context.Context, planName string) ([]database.Node, error)
	GetPlanByID(ctx context.Context, planID uint) (*database.Plan, error)
	GetPlanByName(ctx context.Context, name string) (*database.Plan, error)
	GetProductByID(ctx context.Context, id uint) (*database.Product, error)
	ClaimReminder(ctx context.Context, id uint, bit int, expiresAt time.Time) (bool, error)
	ReleaseReminder(ctx context.Context, id uint, bit int, expiresAt time.Time) error
	ClaimTrafficReminder(ctx context.Context, id uint, bit int) (bool, error)
	ReleaseTrafficReminder(ctx context.Context, id uint, bit int) error
	DeleteSubscriptionNodesBySubscriptionID(ctx context.Context, subID uint) error
	UpsertSubscriptionNode(ctx context.Context, sn *database.SubscriptionNode) error
	GetBroadcastRecipientsStats(ctx context.Context, broadcastID uint) (total, sent, blocked, unreachable, failed int64, report database.BroadcastDeliveryReport, err error)
	InsertAuditLog(ctx context.Context, e *database.AuditLog) error
}

// SyncStore is the persistence seam of service.SyncService and the
// planNodeStore adapter built on it: subscription reads/writes plus the
// subscription-node sync state machine.
type SyncStore interface {
	GetByID(ctx context.Context, id uint) (*database.Subscription, error)
	GetBySubscriptionID(ctx context.Context, subscriptionID uint) ([]database.SubscriptionNode, error)
	GetPendingSync(ctx context.Context) ([]database.SubscriptionNode, error)
	GetPendingBySubscriptionID(ctx context.Context, subscriptionID uint) ([]database.SubscriptionNode, error)
	GetNodeByID(ctx context.Context, id uint) (*database.Node, error)
	GetNodesByPlanID(ctx context.Context, planID uint) ([]database.Node, error)
	// ListActiveSubscriptionIDsByPlan питает reconcile после смены нод плана.
	ListActiveSubscriptionIDsByPlan(ctx context.Context, planID uint) ([]uint, error)
	GetPlanByID(ctx context.Context, planID uint) (*database.Plan, error)
	GetByTelegramID(ctx context.Context, telegramID int64) (*database.Subscription, error)
	GetInviteByCode(ctx context.Context, code string) (*database.Invite, error)
	UpdateSubscription(ctx context.Context, sub *database.Subscription) error
	DeleteSubscriptionNode(ctx context.Context, subID, nodeID uint) error
	DeleteSubscriptionNodesBySubscriptionID(ctx context.Context, subID uint) error
	UpdateSubscriptionNodeStatus(ctx context.Context, subID, nodeID uint, status database.SyncStatus) error
	UpsertSubscriptionNode(ctx context.Context, sn *database.SubscriptionNode) error
	// MarkAllSubscriptionNodesPendingRemove — один атомарный UPDATE всех
	// привязок подписки (депровизия при отзыве/удалении).
	MarkAllSubscriptionNodesPendingRemove(ctx context.Context, subscriptionID uint) error
	MarkActiveNodesPendingUpdate(ctx context.Context, subID uint, targetNodeIDs []uint) error
	UpdateRetry(ctx context.Context, subID, nodeID uint, retryCount int, retryAt *time.Time, lastErr *string) error
	// MarkTrafficResetDone persists that the one-time traffic-counter reset of
	// the current provisioning cycle has completed. Retries after a failed
	// mark-active must not reset again and wipe usage accumulated since.
	MarkTrafficResetDone(ctx context.Context, subID, nodeID uint) error
	// Parked-node recovery: парковка снимается, когда нода снова отвечает.
	GetNodesWithParkedSync(ctx context.Context, parkedAfter time.Time) ([]uint, error)
	// ReleaseParkedNodesOnNode освобождает только биндинги, запаркованные
	// после исчерпания лестницы ретраебельных ошибок (retry_count >=
	// minRetryCount). Терминальные отказы панели (retry_count <
	// minRetryCount) не воскрешаются доступностью ноды.
	ReleaseParkedNodesOnNode(ctx context.Context, nodeID uint, parkedAfter time.Time, minRetryCount int) (int64, error)
	// CountSubscriptionNodesByStatus и CountParkedSubscriptionNodes питают
	// gauge-метрики состояния синка.
	CountSubscriptionNodesByStatus(ctx context.Context) (map[string]int64, error)
	CountParkedSubscriptionNodes(ctx context.Context, parkedAfter time.Time) (int64, error)
}

// OrderStore is the persistence seam of service.OrderService: order lifecycle,
// payment-intent writes, CAS transitions, plus the plan/product/subscription
// reads and audit writes its callbacks need.
type OrderStore interface {
	OrderRepository
	GetByID(ctx context.Context, id uint) (*database.Subscription, error)
	GetByTelegramID(ctx context.Context, telegramID int64) (*database.Subscription, error)
	GetPlanByID(ctx context.Context, planID uint) (*database.Plan, error)
	GetPlanByName(ctx context.Context, name string) (*database.Plan, error)
	GetProductByID(ctx context.Context, id uint) (*database.Product, error)
	InsertAuditLog(ctx context.Context, e *database.AuditLog) error
	// HasPaymentConfirmedByProviderPaymentID сообщает, подтверждался ли ранее
	// платёж с указанным provider_payment_id: авто-возврат Stars не должен
	// возвращать уже исполненный заказ. provider ограничивает поиск одним
	// провайдером — одинаковые id у разных провайдеров не должны совпадать.
	HasPaymentConfirmedByProviderPaymentID(ctx context.Context, provider string, providerPaymentID string) (bool, error)
}

// BotStore is the persistence seam of bot.Handler: broadcast management,
// subscription/plan/product reads for menus and lookups, invite-code reads,
// and audit writes. It also covers the narrower referral seams the handler
// wires its referral cache and handler with.
type BotStore interface {
	BroadcastRepository
	GetByTelegramID(ctx context.Context, telegramID int64) (*database.Subscription, error)
	// GetByID загружает подписку по её id: подтверждение владельца заказа в
	// Stars-потоке идёт через связанную подписку, а не через callback-payload.
	GetByID(ctx context.Context, id uint) (*database.Subscription, error)
	GetLatestSubscriptions(ctx context.Context, limit int) ([]database.Subscription, error)
	CountAllSubscriptions(ctx context.Context) (int64, error)
	CountActiveSubscriptions(ctx context.Context) (int64, error)
	GetTelegramIDByUsername(ctx context.Context, username string) (int64, error)
	GetFilteredTelegramIDCount(ctx context.Context, filter database.BroadcastFilter) (int64, error)
	GetPlanByID(ctx context.Context, planID uint) (*database.Plan, error)
	GetProductByID(ctx context.Context, id uint) (*database.Product, error)
	ListActiveProducts(ctx context.Context) ([]database.Product, error)
	// Stars acceptance flow: прямая загрузка заказа и освобождение pending
	// при ошибке отправки (без повторного RequestPayment в callback).
	GetOrderByID(ctx context.Context, id uint) (*database.Order, error)
	ExpirePendingOrder(ctx context.Context, orderID uint) (bool, error)
	GetInviteByCode(ctx context.Context, code string) (*database.Invite, error)
	GetOrCreateInvite(ctx context.Context, referrerTGID int64, code string) (*database.Invite, error)
	GetInviteByReferrer(ctx context.Context, referrerTGID int64) (*database.Invite, error)
	GetAllReferralCounts(ctx context.Context) (map[int64]int64, error)
	InsertAuditLog(ctx context.Context, e *database.AuditLog) error
	// GetAuditLogByEntity читает события аудита; бот-воркер рассылок
	// использует её, чтобы идемпотентно дописать broadcast_started на resume.
	GetAuditLogByEntity(ctx context.Context, entityType database.EntityType, entityID string, limit int) ([]database.AuditLog, error)
}

// ReferralCountSource feeds bot.ReferralCache with referral counters.
type ReferralCountSource interface {
	GetAllReferralCounts(ctx context.Context) (map[int64]int64, error)
}

// ReferralInviteStore is the persistence seam of bot.ReferralHandler.
type ReferralInviteStore interface {
	GetOrCreateInvite(ctx context.Context, referrerTGID int64, code string) (*database.Invite, error)
	GetInviteByReferrer(ctx context.Context, referrerTGID int64) (*database.Invite, error)
}

// AuditLogWriter is the persistence seam of scheduler.SubscriptionSyncWorker.
type AuditLogWriter interface {
	InsertAuditLog(ctx context.Context, e *database.AuditLog) error
}

// XUIClientReader contains read-only panel operations.
type XUIClientReader interface {
	Ping(ctx context.Context) error
	GetClientTraffic(ctx context.Context, email string) (*xui.ClientTraffic, error)
	// GetClientByEmail возвращает полную карточку клиента по email через
	// GET /panel/api/clients/get/{email}: поля клиента (включая auto-renew
	// профиль, который /clients/traffic не отдаёт) и список inbound'ов.
	GetClientByEmail(ctx context.Context, email string) (*xui.ClientRecord, error)
}

// XUIClientWriter contains panel mutation and lifecycle operations.
type XUIClientWriter interface {
	AddClient(ctx context.Context, inboundIDs []int, email string, trafficBytes int64, expiryTime time.Time) (*xui.ClientConfig, error)
	AddClientWithID(ctx context.Context, req xui.ClientRequest) (*xui.ClientConfig, error)
	UpdateClient(ctx context.Context, req xui.ClientRequest) error
	DeleteClient(ctx context.Context, email string) error
	ResetTraffic(ctx context.Context, email string) error
	Close() error
}

// XUIClient combines panel read and write operations.
type XUIClient interface {
	XUIClientReader
	XUIClientWriter
}

// BotAPI is the narrow Telegram client contract required by handlers and services.
type BotAPI interface {
	Send(c tgbotapi.Chattable) (tgbotapi.Message, error)
	Request(c tgbotapi.Chattable) (*tgbotapi.APIResponse, error)
}

// WebRepository is the composed DB seam for the web/HTTP server: subscription
// aggregation handoff (SubscriptionRepository) plus the invite/trial/plan reads
// its landing pages need. It deliberately drops Node/Order/SubscriptionNode/Product.
type WebRepository interface {
	SubscriptionRepository
	InviteRepository
	TrialRepository
	PlanRepository
}

// vpn.Client is defined in internal/vpn/client.go
