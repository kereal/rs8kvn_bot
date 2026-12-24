// Package database provides persistence, migrations, models, and repositories.
package database

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Sentinel errors returned by Get* functions when a record is not found.
// Callers should use errors.Is to distinguish "not found" from infrastructure/DB errors.
var (
	ErrInviteNotFound             = errors.New("invite not found")
	ErrInviteInvalid              = errors.New("invalid invite")
	ErrInviteNameTaken            = errors.New("invite already exists")
	ErrInviteInUse                = errors.New("invite is used by subscriptions")
	ErrSubscriptionNotFound       = errors.New("subscription not found")
	ErrPlanNotFound               = errors.New("plan not found")
	ErrPlanInvalid                = errors.New("invalid plan")
	ErrPlanNameTaken              = errors.New("plan name already exists")
	ErrPlanProtected              = errors.New("default plan cannot be renamed, deactivated or deleted")
	ErrPlanInUse                  = errors.New("plan is referenced by products or subscriptions")
	ErrOrderNotFound              = errors.New("order not found")
	ErrProductNotFound            = errors.New("product not found")
	ErrProductImmutable           = errors.New("product immutable after order")
	ErrSubscriptionNodeNotFound   = errors.New("subscription node not found")
	ErrNodeNotFound               = errors.New("node not found")
	ErrNodeInvalid                = errors.New("invalid node")
	ErrNodeTypeProtected          = errors.New("node type is immutable")
	ErrNodeInUse                  = errors.New("node is referenced by plans or subscriptions")
	ErrTrialAlreadyActivated      = errors.New("trial already activated")
	ErrBroadcastNotFound          = errors.New("broadcast not found")
	ErrBroadcastRecipientStale    = errors.New("broadcast recipient claim is stale")
	ErrBroadcastRecipientNotFound = errors.New("broadcast recipient not found")
)

const (
	TrialPlanName = "trial"
	FreePlanName  = "free"
)

// Plan traffic quotas in bytes used when seeding a fresh database.
// Both are GiB: 1 GiB for the 3-hour trial, 20 GiB for the free plan.
const (
	TrialPlanTrafficBytes int64 = 1 << 30  // 1073741824 = 1 GiB
	FreePlanTrafficBytes  int64 = 20 << 30 // 21474836480 = 20 GiB
)

type NodeType string

const (
	NodeType3xUI    NodeType = "3x-ui"
	NodeTypeProxman NodeType = "proxman"
	NodeTypeFetch   NodeType = "fetch"
)

// SubscriptionStatus represents the lifecycle state of a subscription.
//
// Это единственный допустимый набор значений: колонка subscriptions.status
// ограничена CHECK-constraint из миграции 033_enforce_subscription_status_check.
// Добавление нового статуса требует и изменения констант, и новой миграции.
//
//   - active   — активная: выдача через субсервер, рассылки, метрики.
//   - expired  — истекла по сроку (зарезервирован; сейчас истечение понижает
//     план до free, оставляя статус active).
//   - paused   — на паузе (зарезервирован, в коде не используется).
//   - canceled — отменена (зарезервирован, в коде не используется).
//   - revoked  — отозвана: VPN-доступ снят, субсервер отдаёт 404, но запись
//     в БД сохраняется (политика «подписки не удаляем»). При повторном
//     заходе пользователя может быть «оживлена» (reanimateRevokedSubscription).
type SubscriptionStatus string

const (
	SubscriptionStatusActive   SubscriptionStatus = "active"
	SubscriptionStatusExpired  SubscriptionStatus = "expired"
	SubscriptionStatusPaused   SubscriptionStatus = "paused"
	SubscriptionStatusCanceled SubscriptionStatus = "canceled"
	SubscriptionStatusRevoked  SubscriptionStatus = "revoked"
)

// Subscription represents a user's VPN subscription.
//
// Telegram ID conventions:
//   - Positive values: привязанные пользователи (уникальный constraint)
//   - Negative values: непривязанные trial подписки (генерируются через generateTrialTelegramID())
//   - 0: не используется (историческая совместимость)
//
// См. generateTrialTelegramID() в trials.go для генерации уникальных отрицательных ID.
type Subscription struct {
	ID uint `gorm:"primaryKey"`
	// TelegramID — уникальный для каждой подписки. Trial подписки используют отрицательные ID.
	TelegramID     int64  `gorm:"uniqueIndex"`
	Username       string `gorm:"size:255;index"`
	ClientID       string `gorm:"size:255;not null;uniqueIndex"`
	SubscriptionID string `gorm:"size:255;not null;uniqueIndex"`
	// ExpiresAt — срок действия подписки. NULL = бессрочная (free-план).
	ExpiresAt      *time.Time `gorm:"index"`
	Status         string     `gorm:"default:active;size:50;index"`
	InviteCode     *string    `gorm:"size:16;index"`
	PlanID         uint       `gorm:"index"`
	ReferredBy     *int64     `gorm:"index"`
	ProductID      *uint      `gorm:"index"`
	StartedAt      *time.Time
	PricePaidCents int64   `gorm:"default:0"`
	Currency       *string `gorm:"size:3"`
	Devices        string  `gorm:"type:text;default:'[]'"` // JSON array of {header_key: value} device entries
	Ips            string  `gorm:"type:text;default:'[]'"` // JSON array of {ip: timestamp} entries
	// LastRequest — дата/время последнего запроса подписки через субсервер (/sub/:id).
	// Обновляется best-effort при каждом запросе клиента. NULL до первого запроса.
	LastRequest   *time.Time `gorm:"index"`
	CreatedAt     time.Time  `gorm:"autoCreateTime"`
	UpdatedAt     time.Time  `gorm:"autoUpdateTime"`
	RemindersSent int        `gorm:"not null;default:0"` // bitmask: 1<<0=3d, 1<<1=1d, 1<<2=3h
	// TrafficRemindersSent — битовая маска отправленных уведомлений о трафике:
	// 1<<0=90% израсходовано, 1<<1=превышен лимит/отключён, 1<<2=сброшен+включён.
	TrafficRemindersSent int `gorm:"not null;default:0"`

	Plan    *Plan              `gorm:"foreignKey:PlanID"`
	Product *Product           `gorm:"foreignKey:ProductID"`
	Orders  []Order            `gorm:"foreignKey:SubscriptionID"`
	Nodes   []SubscriptionNode `gorm:"foreignKey:SubscriptionID"`
}

// Node represents a configured 3x-ui panel source.
type Node struct {
	ID              uint      `gorm:"primaryKey;column:id"`
	Name            string    `gorm:"size:255;column:name"`
	IsActive        bool      `gorm:"default:true;column:is_active"`
	Host            string    `gorm:"size:255;column:host"`
	APIToken        string    `gorm:"size:255;column:api_token"`
	InboundIDs      string    `gorm:"type:text;not null;default:'[]';column:inbound_ids"`
	SubscriptionURL string    `gorm:"size:512;column:subscription_url"`
	Type            NodeType  `gorm:"type:varchar(10);not null;default:3x-ui;column:type" json:"type"`
	CreatedAt       time.Time `gorm:"autoCreateTime;column:created_at"`
	UpdatedAt       time.Time `gorm:"autoUpdateTime;column:updated_at"`

	PlanNodes []PlanNode `gorm:"foreignKey:NodeID"`
}

// Plan represents a subscription plan.
type Plan struct {
	ID           uint   `gorm:"primaryKey;column:id"`
	Name         string `gorm:"size:50;uniqueIndex;column:name"`
	IsActive     bool   `gorm:"not null;default:true;column:is_active"`
	DevicesLimit int    `gorm:"default:1;column:devices_limit"`
	// TrafficLimit — лимит трафика в байтах. 0 = безлимит.
	TrafficLimit int64     `gorm:"default:0;column:traffic_limit"`
	CreatedAt    time.Time `gorm:"autoCreateTime;column:created_at"`
	UpdatedAt    time.Time `gorm:"autoUpdateTime;column:updated_at"`

	Products  []Product  `gorm:"foreignKey:PlanID"`
	PlanNodes []PlanNode `gorm:"foreignKey:PlanID"`
}

// PlanNode is the join model for M2M between Plan and Node.
type PlanNode struct {
	PlanID uint `gorm:"primaryKey;column:plan_id"`
	NodeID uint `gorm:"primaryKey;column:node_id"`

	Plan *Plan `gorm:"foreignKey:PlanID"`
	Node *Node `gorm:"foreignKey:NodeID"`
}

// Product represents a purchasable subscription product bound to a plan.
type Product struct {
	ID           uint      `gorm:"primaryKey;column:id"`
	PlanID       uint      `gorm:"not null;column:plan_id"`
	Name         string    `gorm:"size:255;not null;column:name"`
	DurationDays int       `gorm:"not null;column:duration_days"`
	PriceCents   int64     `gorm:"not null;column:price_cents"`
	Currency     string    `gorm:"size:3;not null;default:RUB;column:currency"`
	IsActive     bool      `gorm:"not null;default:true;column:is_active"`
	CreatedAt    time.Time `gorm:"autoCreateTime;column:created_at"`
	UpdatedAt    time.Time `gorm:"autoUpdateTime;column:updated_at"`

	Plan   *Plan   `gorm:"foreignKey:PlanID"`
	Orders []Order `gorm:"foreignKey:ProductID"`
}

// ChargebackResult describes the atomic order/subscription transition performed
// for a provider chargeback callback. Result.SubscriptionID is intentionally
// absent: callers read it off result.Order.SubscriptionID to avoid a second
// repository lookup.
type ChargebackResult struct {
	Order        *Order
	WasPaid      bool
	Transitioned bool
	Downgraded   bool
}

// Order represents a recorded purchase event for a subscription.
// Statuses: pending | paid | expired | canceled.
//
// Fields:
//   - provider_payment_id — external payment ID from provider.
//   - paid_at — payment confirmation timestamp.
//   - activated_at — subscription activation timestamp.
//   - expires_at — subscription validity granted by this purchase (a snapshot of
//     subscriptions.expires_at at payment time), not an invoice timeout.

type OrderStatus string

const (
	OrderStatusPending  OrderStatus = "pending"
	OrderStatusPaid     OrderStatus = "paid"
	OrderStatusExpired  OrderStatus = "expired"
	OrderStatusCanceled OrderStatus = "canceled"
)

// Payment provider identifiers stored in the payment_provider column.
// Platega is the legacy ruble aggregator; Telegram Stars is the in-Telegram
// XTR provider.
const (
	PaymentProviderPlatega       = "platega"
	PaymentProviderTelegramStars = "telegram_stars"
)

type Order struct {
	ID                       uint        `gorm:"primaryKey;column:id"`
	SubscriptionID           uint        `gorm:"not null;column:subscription_id"`
	ProductID                uint        `gorm:"not null;column:product_id"`
	Status                   OrderStatus `gorm:"not null;size:16;column:status"`
	AmountCents              int64       `gorm:"not null;column:amount_cents"`
	CallbackAmountCents      *int64      `gorm:"column:callback_amount_cents"` // фактически списано с клиента (с учётом комиссии)
	ProviderFeeCents         *int64      `gorm:"column:provider_fee_cents"`    // комиссия провайдера из API транзакции (best-effort)
	Currency                 string      `gorm:"size:3;not null;default:RUB;column:currency"`
	PaymentProvider          string      `gorm:"column:payment_provider"`
	ProviderPaymentID        string      `gorm:"column:provider_payment_id"`
	CreatedAt                time.Time   `gorm:"not null;column:created_at"`
	PaidAt                   *time.Time  `gorm:"column:paid_at"`
	ActivatedAt              *time.Time  `gorm:"column:activated_at"`
	ExpiresAt                *time.Time  `gorm:"column:expires_at"`
	PaymentURL               string      `gorm:"column:payment_url"`
	PaymentExpiresAt         *time.Time  `gorm:"column:payment_expires_at"`
	PaymentCreationUncertain bool        `gorm:"not null;default:false;column:payment_creation_uncertain"`

	Subscription *Subscription `gorm:"foreignKey:SubscriptionID"`
	Product      *Product      `gorm:"foreignKey:ProductID"`
}

// Invite represents a referral invite code.
type Invite struct {
	Code         string    `gorm:"primaryKey;size:16"`
	ReferrerTGID int64     `gorm:"index;not null"`
	CreatedAt    time.Time `gorm:"autoCreateTime"`

	Subscriptions []Subscription `gorm:"foreignKey:InviteCode"`
}

// InviteNameTakenError — занятый код или уникальный referrer_tg_id (миграция 004).
// Details["field"] равно "code" или "referrer_tg_id": панель показывает,
// какое именно поле конфликтует. errors.Is(err, ErrInviteNameTaken) работает.
type InviteNameTakenError struct {
	Details map[string]string
}

func (e *InviteNameTakenError) Error() string { return ErrInviteNameTaken.Error() }

func (e *InviteNameTakenError) Is(target error) bool { return target == ErrInviteNameTaken }

// InviteInUseError — есть подписки, привязанные к коду (subscriptions.invite_code).
// Details["subscriptions"] — их число: панель показывает его в тексте отказа.
type InviteInUseError struct {
	Details map[string]int64
}

func (e *InviteInUseError) Error() string { return ErrInviteInUse.Error() }

func (e *InviteInUseError) Is(target error) bool { return target == ErrInviteInUse }

// BroadcastStatus represents the lifecycle state of a broadcast.
//
// Это единственный допустимый набор значений: колонка broadcasts.status
// ограничена CHECK-constraint из миграции 036_create_broadcasts.
// Добавление нового статуса требует и изменения констант, и новой миграции.
//
//   - scheduled — рассылка создана (запланирована), отправка не начиналась.
//   - running   — отправка в процессе.
//   - completed — отправка завершена полностью.
//   - failed    — прервана ошибкой БД при получении батчей получателей.
//   - canceled  — прервана таймаутом/отменой; в отчёте только обработанные.
type BroadcastStatus string

const (
	BroadcastStatusScheduled BroadcastStatus = "scheduled"
	BroadcastStatusRunning   BroadcastStatus = "running"
	BroadcastStatusCompleted BroadcastStatus = "completed"
	BroadcastStatusFailed    BroadcastStatus = "failed"
	BroadcastStatusCanceled  BroadcastStatus = "canceled"
)

// Broadcast — карточка одной массовой рассылки (таблица broadcasts).
//
// Поля:
//   - Filters        — JSON-таргетинг аудитории (см. BroadcastFilter,
//     ParseBroadcastFilter, applyBroadcastFilter); '{}' = без ограничений.
//   - DeliveryReport — JSON-отчёт по получателям: delivered/blocked/errors
//     (см. BroadcastDeliveryReport). Счётчики Sent/Blocked/FailedCount хранятся
//     отдельно, чтобы список рассылок не читал большой JSON.
//   - RecipientsState — JSON snapshot аудитории и состояния доставки каждого
//     получателя; хранится в этой же строке для восстановления без отдельной
//     таблицы.
type Broadcast struct {
	ID               uint   `gorm:"primaryKey"`
	Name             string `gorm:"size:255;not null"`
	Filters          string `gorm:"type:text;not null;default:'{}'"`
	MessageText      string `gorm:"type:text;not null"`
	Status           string `gorm:"not null;size:16;default:scheduled"`
	PlannedAt        *time.Time
	StartedAt        *time.Time
	FinishedAt       *time.Time
	RecipientsTotal  int64      `gorm:"not null;default:0"`
	SentCount        int64      `gorm:"not null;default:0"`
	BlockedCount     int64      `gorm:"not null;default:0"`
	FailedCount      int64      `gorm:"not null;default:0"`
	UnreachableCount int64      `gorm:"not null;default:0"`
	DeliveryReport   string     `gorm:"type:text;not null;default:'{}'"`
	LastError        string     `gorm:"type:text;not null;default:''"`
	RetryAt          *time.Time `gorm:"index"`
	RetryCount       int        `gorm:"not null;default:0"`
	// IdempotencyKey — ключ идемпотентного создания из панели (миграция 042,
	// уникальный индекс idx_broadcasts_idempotency_key). NULL для рассылок
	// без ключа: в SQLite уникальный индекс допускает несколько NULL.
	IdempotencyKey *string `gorm:"index:idx_broadcasts_idempotency_key,unique"`
	// RecipientsState stores the immutable audience snapshot and per-recipient
	// delivery state as JSON. It keeps broadcast recovery durable without a
	// separate recipient table.
	RecipientsState string    `gorm:"type:text;not null;default:'{\"snapshot\":false,\"recipients\":[]}'"`
	CreatedAt       time.Time `gorm:"autoCreateTime"`
	UpdatedAt       time.Time `gorm:"autoUpdateTime"`
}

// BroadcastSendError описывает одного получателя, которому сообщение не
// доставлено по причине, отличной от блокировки бота.
type BroadcastSendError struct {
	TelegramID int64  `json:"telegram_id"`
	Error      string `json:"error"`
}

// BroadcastDeliveryReport — JSON-отчёт рассылки: списки telegram_id по исходам.
type BroadcastDeliveryReport struct {
	Delivered    []int64              `json:"delivered"`
	Blocked      []int64              `json:"blocked"`
	Unreachable  []int64              `json:"unreachable"`
	Errors       []BroadcastSendError `json:"errors"`
	NotProcessed []int64              `json:"not_processed"`
}

// BroadcastRecipientStatus represents the durable delivery state of one
// recipient in a broadcast snapshot. Delivery outcomes are copied to
// BroadcastDeliveryReport so the admin can inspect delivered and blocked IDs.
type BroadcastRecipientStatus string

const (
	BroadcastRecipientPending     BroadcastRecipientStatus = "pending"
	BroadcastRecipientSending     BroadcastRecipientStatus = "sending"
	BroadcastRecipientSent        BroadcastRecipientStatus = "sent"
	BroadcastRecipientBlocked     BroadcastRecipientStatus = "blocked"
	BroadcastRecipientUnreachable BroadcastRecipientStatus = "unreachable"
	BroadcastRecipientFailed      BroadcastRecipientStatus = "failed"
)

// SyncStatus represents the synchronization status of a subscription on a VPN node.
// Statuses: active | pending_add | pending_remove | pending_update.
//
// Values:
//   - active — нода добавлена и последняя синхронизация прошла успешно.
//   - pending_add — запрошено добавление ноды, операция ещё не выполнена на панели.
//   - pending_remove — запрошено удаление ноды, операция ещё не выполнена на панели.
//   - pending_update — запрошено обновление конфигурации ноды (например, смена тарифа).
//
// State machine:
//   - pending_add -> active after successful create or successful fallback update
//   - pending_update -> active after successful update
//   - pending_remove -> row deletion after successful delete or idempotent not-found
//   - any pending_* state stays pending and gets retry metadata on transient failures
type SyncStatus string

const (
	SyncStatusActive        SyncStatus = "active"
	SyncStatusPendingAdd    SyncStatus = "pending_add"
	SyncStatusPendingRemove SyncStatus = "pending_remove"
	SyncStatusPendingUpdate SyncStatus = "pending_update"
)

// SubscriptionNode represents the actual synchronization state of a specific
// subscription with a specific VPN node (not plan-level, but concrete pair).
type SubscriptionNode struct {
	SubscriptionID uint       `gorm:"primaryKey;column:subscription_id"`
	NodeID         uint       `gorm:"primaryKey;column:node_id"`
	Status         SyncStatus `gorm:"not null;size:16;column:status"`
	RetryCount     int        `gorm:"not null;default:0;column:retry_count"`
	RetryAt        *time.Time `gorm:"column:retry_at"`
	LastError      *string    `gorm:"type:text;column:last_error"`
	// TrafficResetDone отмечает, что одноразовый сброс счётчика трафика этого
	// цикла провижининга уже выполнен. Переходы в pending_add/pending_update
	// обнуляют его (см. UpdateSubscriptionNodeStatus, MarkActiveNodesPendingUpdate),
	// так что смена тарифа снова требует сброс, а ретрай после упавшей записи
	// active не стирает накопленный с момента сброса трафик.
	TrafficResetDone bool      `gorm:"not null;default:false;column:traffic_reset_done"`
	UpdatedAt        time.Time `gorm:"not null;autoUpdateTime;column:updated_at"`
}

// TrialRequest tracks trial requests for rate limiting.
type TrialRequest struct {
	ID        uint      `gorm:"primaryKey"`
	IP        string    `gorm:"size:45;index"`
	CreatedAt time.Time `gorm:"autoCreateTime"`
}

// SubscriptionFull holds a subscription together with its plan and active nodes.
type SubscriptionFull struct {
	Subscription Subscription
	Plan         Plan
	Nodes        []Node
}

// SubscriptionTrafficTarget pairs an active subscription with its plan's
// traffic limit in bytes. TrafficLimit is guaranteed to be > 0; subscriptions
// on unlimited plans (traffic_limit = 0) are excluded.
type SubscriptionTrafficTarget struct {
	Subscription

	TrafficLimit int64
}

// PoolStats contains database connection pool statistics.
type PoolStats struct {
	MaxOpen       int
	Open          int
	InUse         int
	Idle          int
	WaitCount     int64
	WaitDuration  time.Duration
	MaxIdleClosed int64
}

func (PlanNode) TableName() string {
	return "plan_nodes"
}

func (Product) TableName() string {
	return "products"
}

func (Order) TableName() string {
	return "orders"
}

func (Node) TableName() string {
	return "nodes"
}

func (Plan) TableName() string {
	return "plans"
}

func (Subscription) TableName() string {
	return "subscriptions"
}

func (Invite) TableName() string {
	return "invites"
}

func (TrialRequest) TableName() string {
	return "trial_requests"
}

func (SubscriptionNode) TableName() string {
	return "subscription_nodes"
}

func (Broadcast) TableName() string {
	return "broadcasts"
}

// IsExpired returns true if the subscription has expired.
// A nil ExpiresAt means the subscription is perpetual (no expiry set).
func (s *Subscription) IsExpired() bool {
	if s.ExpiresAt == nil {
		return false
	}

	return time.Now().After(*s.ExpiresAt)
}

// IsActive returns true if the subscription is active and not expired.
func (s *Subscription) IsActive() bool {
	return s.Status == string(SubscriptionStatusActive) && !s.IsExpired()
}

// IsPaid reports whether the subscription is on a paid (premium) tier, i.e. a
// product was purchased and/or money was actually paid. Both fields are set by
// the payment flow and cleared on any downgrade to the free plan (chargeback,
// expiry, reanimation, admin /setplan on free). Admin plan overrides that do not
// involve payment (e.g. /setplan onto a premium plan) intentionally do NOT count
// as paid here.
func (s *Subscription) IsPaid() bool {
	return s != nil && (s.ProductID != nil || s.PricePaidCents > 0)
}

// ParseDevices parses the Devices JSON string into a slice of header maps.
func (s *Subscription) ParseDevices() ([]map[string]string, error) {
	if s.Devices == "" {
		return []map[string]string{}, nil
	}

	var devices []map[string]string

	err := json.Unmarshal([]byte(s.Devices), &devices)
	if err != nil {
		return nil, fmt.Errorf("failed to unmarshal devices: %w", err)
	}

	return devices, nil
}

// SetDevices serializes a slice of header maps into the Devices JSON string.
func (s *Subscription) SetDevices(devices []map[string]string) error {
	data, err := json.Marshal(devices)
	if err != nil {
		return fmt.Errorf("failed to marshal devices: %w", err)
	}

	s.Devices = string(data)

	return nil
}

// ParseIPs parses the Ips JSON string into a slice of ip->timestamp maps.
func (s *Subscription) ParseIPs() ([]map[string]string, error) {
	if s.Ips == "" {
		return []map[string]string{}, nil
	}

	var ips []map[string]string

	err := json.Unmarshal([]byte(s.Ips), &ips)
	if err != nil {
		return nil, fmt.Errorf("failed to unmarshal ips: %w", err)
	}

	return ips, nil
}

// SetIPs serializes a slice of ip->timestamp maps into the Ips JSON string.
func (s *Subscription) SetIPs(ips []map[string]string) error {
	data, err := json.Marshal(ips)
	if err != nil {
		return fmt.Errorf("failed to marshal ips: %w", err)
	}

	s.Ips = string(data)

	return nil
}

// ParseDeliveryReport декодирует JSON-отчёт рассылки. Пустая строка возвращает
// пустой отчёт с инициализированными (не nil) списками; некорректный JSON —
// ошибку.
func (c *Broadcast) ParseDeliveryReport() (*BroadcastDeliveryReport, error) {
	report := &BroadcastDeliveryReport{}
	if c.DeliveryReport == "" {
		report.Delivered = []int64{}
		report.Blocked = []int64{}
		report.Unreachable = []int64{}
		report.Errors = []BroadcastSendError{}
		report.NotProcessed = []int64{}

		return report, nil
	}

	err := json.Unmarshal([]byte(c.DeliveryReport), report)
	if err != nil {
		return nil, fmt.Errorf("failed to unmarshal broadcast delivery report: %w", err)
	}

	if report.Delivered == nil {
		report.Delivered = []int64{}
	}
	if report.Blocked == nil {
		report.Blocked = []int64{}
	}
	if report.Unreachable == nil {
		report.Unreachable = []int64{}
	}
	if report.Errors == nil {
		report.Errors = []BroadcastSendError{}
	}
	if report.NotProcessed == nil {
		report.NotProcessed = []int64{}
	}

	return report, nil
}

// SetDeliveryReport сериализует отчёт рассылки в JSON-поле.
func (c *Broadcast) SetDeliveryReport(report *BroadcastDeliveryReport) error {
	if report == nil {
		c.DeliveryReport = "{}"

		return nil
	}

	data, err := json.Marshal(report)
	if err != nil {
		return fmt.Errorf("failed to marshal broadcast delivery report: %w", err)
	}

	c.DeliveryReport = string(data)

	return nil
}

func (n *Node) ParseInboundIDs() ([]int, error) {
	if n.InboundIDs == "" {
		return []int{}, nil
	}

	var ids []int

	err := json.Unmarshal([]byte(n.InboundIDs), &ids)
	if err != nil {
		return nil, fmt.Errorf("failed to unmarshal inbound_ids: %w", err)
	}

	return ids, nil
}

func (n *Node) SetInboundIDs(ids []int) error {
	if len(ids) == 0 {
		n.InboundIDs = "[]"
		return nil
	}

	data, err := json.Marshal(ids)
	if err != nil {
		return fmt.Errorf("failed to marshal inbound_ids: %w", err)
	}

	n.InboundIDs = string(data)

	return nil
}

// DefaultInboundIDs is used when a node has no inbound IDs configured.
// Changing this value in one place updates all fallback paths.
var DefaultInboundIDs = []int{1}

// ResolveInboundIDs returns the node's inbound IDs, falling back to DefaultInboundIDs
// when the stored list is empty or malformed. Callers must not repeat this fallback.
func (n *Node) ResolveInboundIDs() []int {
	ids, err := n.ParseInboundIDs()
	if err != nil || len(ids) == 0 {
		out := make([]int, len(DefaultInboundIDs))
		copy(out, DefaultInboundIDs)

		return out
	}

	out := make([]int, len(ids))
	copy(out, ids)

	return out
}
