package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// GetByTelegramID retrieves an active subscription by Telegram ID.
func (s *Service) GetByTelegramID(ctx context.Context, telegramID int64) (*Subscription, error) {
	var sub Subscription

	result := s.db.WithContext(ctx).
		Where("telegram_id = ? AND status = ?", telegramID, string(SubscriptionStatusActive)).
		Order("created_at DESC").
		First(&sub)
	if result.Error != nil {
		if errors.Is(result.Error, gorm.ErrRecordNotFound) {
			return nil, ErrSubscriptionNotFound
		}

		return nil, fmt.Errorf("failed to get subscription by telegram ID: %w", result.Error)
	}

	return &sub, nil
}

// GetAnyByTelegramID retrieves a subscription by Telegram ID regardless of status.
// Unlike GetByTelegramID (which only returns active subscriptions), this is used
// to recover a subscription that was left in a non-active state (e.g. "revoked")
// after a partially-failed delete, so it can be reanimated instead of creating a
// duplicate row that violates the telegram_id uniqueness expectation.
func (s *Service) GetAnyByTelegramID(ctx context.Context, telegramID int64) (*Subscription, error) {
	var sub Subscription

	result := s.db.WithContext(ctx).
		Where("telegram_id = ?", telegramID).
		Order("created_at DESC").
		First(&sub)
	if result.Error != nil {
		if errors.Is(result.Error, gorm.ErrRecordNotFound) {
			return nil, ErrSubscriptionNotFound
		}

		return nil, fmt.Errorf("failed to get subscription by telegram ID: %w", result.Error)
	}

	return &sub, nil
}

// GetByID retrieves a subscription by its database ID.
func (s *Service) GetByID(ctx context.Context, id uint) (*Subscription, error) {
	var sub Subscription

	result := s.db.WithContext(ctx).First(&sub, id)
	if result.Error != nil {
		if errors.Is(result.Error, gorm.ErrRecordNotFound) {
			return nil, ErrSubscriptionNotFound
		}

		return nil, fmt.Errorf("failed to get subscription: %w", result.Error)
	}

	return &sub, nil
}

// CreateSubscription creates a new subscription.
// If inviteCode is non-empty and resolves to a valid Invite, sub.InviteCode and sub.ReferredBy
// are populated atomically inside the same transaction.
func (s *Service) CreateSubscription(ctx context.Context, sub *Subscription, inviteCode string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if inviteCode != "" {
			var inv Invite

			err := tx.Where("code = ?", inviteCode).First(&inv).Error
			if err == nil {
				inviteVal := inviteCode
				sub.InviteCode = &inviteVal
				referredBy := inv.ReferrerTGID
				sub.ReferredBy = &referredBy
			} else if !errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("failed to resolve invite: %w", err)
			}
		}

		err := tx.Create(sub).Error
		if err != nil {
			return fmt.Errorf("failed to create new subscription: %w", err)
		}

		return nil
	})
}

// UpdateSubscription updates an existing subscription.
// UpdateSubscription updates lifecycle fields without touching reminder state
// unless the caller explicitly modified RemindersSent (all callers load the row
// first, so persisting it is a no-op unless changed).
func (s *Service) UpdateSubscription(ctx context.Context, sub *Subscription) error {
	result := s.db.WithContext(ctx).Model(&Subscription{}).
		Where("id = ?", sub.ID).
		Select("telegram_id", "username", "client_id", "subscription_id", "expires_at", "status", "invite_code", "plan_id", "referred_by", "devices", "ips", "product_id", "started_at", "price_paid_cents", "currency", "reminders_sent").
		Updates(sub)
	if result.Error != nil {
		return fmt.Errorf("failed to update subscription: %w", result.Error)
	}

	if result.RowsAffected == 0 {
		return ErrSubscriptionNotFound
	}

	return nil
}

// DeleteSubscriptionByID hard-deletes a subscription by its database ID.
// This is the ONLY physical subscription deletion in the product, used by the
// admin /del flow. Everything else only changes subscription status.
func (s *Service) DeleteSubscriptionByID(ctx context.Context, id uint) (*Subscription, error) {
	var deleted Subscription

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		result := tx.First(&deleted, id)
		if result.Error != nil {
			return result.Error
		}

		result = tx.Delete(&deleted)
		if result.Error != nil {
			return result.Error
		}

		if result.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}

		return nil
	})
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrSubscriptionNotFound
		}

		return nil, fmt.Errorf("failed to delete subscription: %w", err)
	}

	return &deleted, nil
}

// MarkSubscriptionRevokedCAS flips the subscription to revoked only when the
// current status allows it. The transition rewrites status and updated_at and
// nothing else: the previous full-row UPDATE could overwrite a paid activation
// that ConfirmOrderPaidCAS committed between the read and the write.
//
// applied=false means the row was already revoked/canceled (or gone); the caller
// treats that as "nothing to revoke" instead of reporting a false success.
func (s *Service) MarkSubscriptionRevokedCAS(ctx context.Context, id uint) (bool, error) {
	result := s.db.WithContext(ctx).Model(&Subscription{}).
		Where("id = ? AND status NOT IN ?", id, []string{
			string(SubscriptionStatusRevoked),
			string(SubscriptionStatusCanceled),
		}).
		Updates(map[string]any{
			"status":     string(SubscriptionStatusRevoked),
			"updated_at": time.Now().UTC(),
		})
	if result.Error != nil {
		return false, fmt.Errorf("mark subscription %d revoked: %w", id, result.Error)
	}

	return result.RowsAffected > 0, nil
}

// UpdateSubscriptionAdminPlanParams carries exactly the fields an admin plan
// override owns. Fields absent here (PricePaidCents, Currency, ProductID) are
// never touched by the write, so a payment that commits between the admin's
// read and the write keeps its money fields.
type UpdateSubscriptionAdminPlanParams struct {
	SubscriptionID uint
	PlanID         uint
	Status         string
	ExpiresAt      *time.Time
	StartedAt      *time.Time
	// ClearPaidState zeroes product/price/currency (free-plan downgrade).
	ClearPaidState bool
}

// UpdateSubscriptionAdminPlan atomically applies an admin plan override to the
// subscription row. The read-modify-write runs in one transaction that takes
// the same row lock ConfirmOrderPaidCAS takes: a payment confirmed concurrently
// either lands before the lock (the admin write then starts from the paid row)
// or after the commit (the payment wins and the admin write cannot resurrect
// the pre-payment snapshot). What is permanently gone is the round-trip where
// the admin's pre-payment read-model overwrote plan/expiry/price committed by
// a payment callback.
//
// Payment-owned fields (price_paid_cents, currency, product_id) are preserved
// from the locked row unless ClearPaidState explicitly resets them (free plan).
// Returns the subscription as it stands after the write.
func (s *Service) UpdateSubscriptionAdminPlan(ctx context.Context, p UpdateSubscriptionAdminPlanParams) (*Subscription, error) {
	var updated Subscription

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var current Subscription

		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&current, p.SubscriptionID).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return fmt.Errorf("subscription %d: %w", p.SubscriptionID, ErrSubscriptionNotFound)
			}

			return fmt.Errorf("load subscription %d for admin plan update: %w", p.SubscriptionID, err)
		}

		updates := map[string]any{
			"plan_id":        p.PlanID,
			"status":         p.Status,
			"expires_at":     p.ExpiresAt,
			"started_at":     p.StartedAt,
			"reminders_sent": 0,
		}

		if p.ClearPaidState {
			updates["product_id"] = nil
			updates["price_paid_cents"] = 0
			updates["currency"] = nil
		}

		err = tx.Model(&Subscription{}).Where("id = ?", p.SubscriptionID).Updates(updates).Error
		if err != nil {
			return fmt.Errorf("admin plan update subscription %d: %w", p.SubscriptionID, err)
		}

		err = tx.First(&updated, p.SubscriptionID).Error
		if err != nil {
			return fmt.Errorf("reload subscription %d after admin plan update: %w", p.SubscriptionID, err)
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return &updated, nil
}

// ListActiveSubscriptionIDsByPlan returns the IDs of active subscriptions on
// the plan. The admin panel calls it after replacing a plan's node set so the
// DB-setup phase can move every affected subscription onto the new nodes.
func (s *Service) ListActiveSubscriptionIDsByPlan(ctx context.Context, planID uint) ([]uint, error) {
	var ids []uint

	err := s.db.WithContext(ctx).
		Model(&Subscription{}).
		Where("plan_id = ? AND status = ?", planID, string(SubscriptionStatusActive)).
		Order("id ASC").
		Pluck("id", &ids).Error
	if err != nil {
		return nil, fmt.Errorf("list active subscriptions for plan %d: %w", planID, err)
	}

	return ids, nil
}

// GetLatestSubscriptions retrieves the latest N subscriptions ordered by creation date.
func (s *Service) GetLatestSubscriptions(ctx context.Context, limit int) ([]Subscription, error) {
	var subs []Subscription

	result := s.db.WithContext(ctx).
		Where("status = ?", string(SubscriptionStatusActive)).
		Order("created_at DESC").
		Limit(limit).
		Find(&subs)
	if result.Error != nil {
		return nil, fmt.Errorf("failed to get latest subscriptions: %w", result.Error)
	}

	return subs, nil
}

// GetAllSubscriptions retrieves all subscriptions (for admin stats and reconciliation).
func (s *Service) GetAllSubscriptions(ctx context.Context) ([]Subscription, error) {
	var subs []Subscription

	result := s.db.WithContext(ctx).Find(&subs)
	if result.Error != nil {
		return nil, fmt.Errorf("failed to get all subscriptions: %w", result.Error)
	}

	return subs, nil
}

// CountAllSubscriptions returns the total number of subscriptions.
func (s *Service) CountAllSubscriptions(ctx context.Context) (int64, error) {
	var count int64

	result := s.db.WithContext(ctx).
		Model(&Subscription{}).
		Count(&count)
	if result.Error != nil {
		return 0, fmt.Errorf("failed to count all subscriptions: %w", result.Error)
	}

	return count, nil
}

// CountActiveSubscriptions returns the number of active subscriptions.
func (s *Service) CountActiveSubscriptions(ctx context.Context) (int64, error) {
	var count int64

	result := s.db.WithContext(ctx).
		Model(&Subscription{}).
		Where("status = ?", string(SubscriptionStatusActive)).
		Count(&count)
	if result.Error != nil {
		return 0, fmt.Errorf("failed to count active subscriptions: %w", result.Error)
	}

	return count, nil
}

// CountPremiumSubscriptions returns active subscriptions that use a paid plan.
func (s *Service) CountPremiumSubscriptions(ctx context.Context) (int64, error) {
	var count int64

	result := s.db.WithContext(ctx).
		Table("subscriptions").
		Joins("JOIN plans ON plans.id = subscriptions.plan_id").
		Where("subscriptions.status = ? AND (subscriptions.product_id IS NOT NULL OR subscriptions.price_paid_cents > 0)", string(SubscriptionStatusActive)).
		Count(&count)
	if result.Error != nil {
		return 0, fmt.Errorf("failed to count premium subscriptions: %w", result.Error)
	}

	return count, nil
}

// CountFreeSubscriptions returns active non-trial subscriptions without a paid purchase.
func (s *Service) CountFreeSubscriptions(ctx context.Context) (int64, error) {
	var count int64

	result := s.db.WithContext(ctx).
		Model(&Subscription{}).
		Where("status = ? AND telegram_id > 0 AND product_id IS NULL AND price_paid_cents = 0", string(SubscriptionStatusActive)).
		Count(&count)
	if result.Error != nil {
		return 0, fmt.Errorf("failed to count free subscriptions: %w", result.Error)
	}

	return count, nil
}

// CountTrialSubscriptions returns the number of trial subscriptions (telegram_id < 0).
func (s *Service) CountTrialSubscriptions(ctx context.Context) (int64, error) {
	var count int64

	result := s.db.WithContext(ctx).
		Model(&Subscription{}).
		Where("telegram_id < 0").
		Count(&count)
	if result.Error != nil {
		return 0, fmt.Errorf("failed to count trial subscriptions: %w", result.Error)
	}

	return count, nil
}

// GetSubscriptionStatus returns subscription status and expiry time for the
// subscription server (since v2.3.0) — it avoids the full JOIN with plans and
// sources required by GetSubscriptionWithPlanAndNodes. Returns
// ErrSubscriptionNotFound if no row matches.
//
// For Free (unlimited) subscriptions, ExpiresAt is time.Time{} (zero value),
// since the database stores NULL. Callers should check !expiryTime.IsZero()
// before comparing against time.Now().
func (s *Service) GetSubscriptionStatus(ctx context.Context, subscriptionID string) (string, time.Time, error) {
	var row struct {
		Status    string
		ExpiresAt time.Time
	}

	result := s.db.WithContext(ctx).
		Table("subscriptions").
		Select("status, expires_at").
		Where("subscription_id = ?", subscriptionID).
		Take(&row)
	if result.Error != nil {
		if errors.Is(result.Error, gorm.ErrRecordNotFound) {
			return "", time.Time{}, ErrSubscriptionNotFound
		}

		return "", time.Time{}, result.Error
	}

	return row.Status, row.ExpiresAt, nil
}

// GetWithPlanAndNodes returns a currently servable subscription (active and
// not expired) by subscription ID together with its plan and active nodes.
func (s *Service) GetWithPlanAndNodes(ctx context.Context, subscriptionID string) (*SubscriptionFull, error) {
	var result SubscriptionFull

	subQuery := s.db.WithContext(ctx).
		Where("subscription_id = ? AND status = ? AND (expires_at IS NULL OR expires_at > ?)",
			subscriptionID, string(SubscriptionStatusActive), time.Now())

	err := subQuery.First(&result.Subscription).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrSubscriptionNotFound
		}

		return nil, fmt.Errorf("failed to get subscription: %w", err)
	}

	var plan Plan

	err = s.db.WithContext(ctx).First(&plan, result.Subscription.PlanID).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrPlanNotFound
		}

		return nil, fmt.Errorf("failed to get plan: %w", err)
	}

	result.Plan = plan

	err = s.db.WithContext(ctx).
		Table("nodes").
		Select("nodes.*").
		Joins("JOIN plan_nodes ON plan_nodes.node_id = nodes.id").
		Where("plan_nodes.plan_id = ? AND nodes.is_active = ?", result.Plan.ID, true).
		Find(&result.Nodes).Error
	if err != nil {
		return nil, fmt.Errorf("failed to get nodes: %w", err)
	}

	return &result, nil
}

// UpdateDevices updates only the devices JSON column for a subscription.
func (s *Service) UpdateDevices(ctx context.Context, id uint, devicesJSON string) error {
	result := s.db.WithContext(ctx).Model(&Subscription{}).Where("id = ?", id).Update("devices", devicesJSON)
	if result.Error != nil {
		return fmt.Errorf("failed to update subscription devices: %w", result.Error)
	}

	if result.RowsAffected == 0 {
		return ErrSubscriptionNotFound
	}

	return nil
}

// UpdateIPs updates only the ips JSON column for a subscription.
func (s *Service) UpdateIPs(ctx context.Context, id uint, ipsJSON string) error {
	result := s.db.WithContext(ctx).Model(&Subscription{}).Where("id = ?", id).Update("ips", ipsJSON)
	if result.Error != nil {
		return fmt.Errorf("failed to update subscription ips: %w", result.Error)
	}

	if result.RowsAffected == 0 {
		return ErrSubscriptionNotFound
	}

	return nil
}

// UpdateLastRequest обновляет колонку last_request текущим временем
// для подписки, идентифицированной строковым subscription_id.
// Используется субсервером при каждом запросе клиента (best-effort):
// ошибки логируются вызывающим кодом и не блокируют выдачу подписки.
func (s *Service) UpdateLastRequest(ctx context.Context, subscriptionID string) error {
	now := time.Now().UTC()

	result := s.db.WithContext(ctx).Model(&Subscription{}).
		Where("subscription_id = ?", subscriptionID).
		Update("last_request", now)
	if result.Error != nil {
		return fmt.Errorf("failed to update subscription last_request: %w", result.Error)
	}

	if result.RowsAffected == 0 {
		return ErrSubscriptionNotFound
	}

	return nil
}

// ExpireSubscriptionPlanInTxFn materializes DB-side VPN sync prerequisites while
// the expiry transaction is open. It must not perform external network calls.
type ExpireSubscriptionPlanInTxFn func(ctx context.Context, tx *gorm.DB, subscriptionID uint, freePlanID uint) error

// ExpireSubscriptionWithPlanCAS atomically downgrades an expired subscription and
// creates the pending node-sync state needed to deprovision its previous plan.
func (s *Service) ExpireSubscriptionWithPlanCAS(ctx context.Context, id uint, freePlanID uint, applyPlan ExpireSubscriptionPlanInTxFn) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		result := tx.Model(&Subscription{}).Where("id = ? AND status = ? AND expires_at IS NOT NULL AND expires_at <= ?", id, string(SubscriptionStatusActive), time.Now().UTC()).
			Updates(map[string]any{
				"status":           string(SubscriptionStatusActive),
				"expires_at":       nil,
				"plan_id":          freePlanID,
				"product_id":       nil,
				"started_at":       nil,
				"price_paid_cents": 0,
				"currency":         nil,
			})
		if result.Error != nil {
			return fmt.Errorf("expire subscription: %w", result.Error)
		}

		if result.RowsAffected == 0 {
			var current Subscription

			err := tx.First(&current, id).Error
			switch {
			case errors.Is(err, gorm.ErrRecordNotFound):
				return ErrSubscriptionNotFound
			case err != nil:
				return fmt.Errorf("reload subscription after expiry race: %w", err)
			case current.Status == string(SubscriptionStatusActive) &&
				current.PlanID == freePlanID &&
				current.ExpiresAt == nil &&
				current.ProductID == nil &&
				current.StartedAt == nil &&
				current.PricePaidCents == 0 &&
				current.Currency == nil:
				return nil
			}

			return fmt.Errorf("expire subscription %d: state changed concurrently", id)
		}

		if applyPlan != nil {
			err := applyPlan(ctx, tx, id, freePlanID)
			if err != nil {
				return fmt.Errorf("apply free plan after expiry: %w", err)
			}
		}

		return nil
	})
}

// ExpireSubscription downgrades the subscription to the free plan and clears expires_at.
func (s *Service) ExpireSubscription(ctx context.Context, id uint, freePlanID uint) error {
	result := s.db.WithContext(ctx).Model(&Subscription{}).Where("id = ?", id).
		Updates(map[string]any{
			"status":           string(SubscriptionStatusActive),
			"expires_at":       nil,
			"plan_id":          freePlanID,
			"product_id":       nil,
			"started_at":       nil,
			"price_paid_cents": 0,
			"currency":         nil,
		})
	if result.Error != nil {
		return fmt.Errorf("failed to expire subscription: %w", result.Error)
	}

	if result.RowsAffected == 0 {
		return ErrSubscriptionNotFound
	}

	return nil
}

// GetExpiredPaidSubscriptions returns active subscriptions that have expired and are not on free or trial plans.
func (s *Service) GetExpiredPaidSubscriptions(ctx context.Context, now time.Time) ([]Subscription, error) {
	var subs []Subscription

	nonExpiringPlanSubQuery := s.db.WithContext(ctx).
		Select("id").
		Table("plans").
		Where("name IN ?", []string{FreePlanName, TrialPlanName})

	result := s.db.WithContext(ctx).
		Where("expires_at <= ? AND status = ? AND plan_id NOT IN (?)",
			now, string(SubscriptionStatusActive), nonExpiringPlanSubQuery).
		Find(&subs)
	if result.Error != nil {
		return nil, fmt.Errorf("failed to get expired paid subscriptions: %w", result.Error)
	}

	return subs, nil
}

// GetTelegramIDByUsername returns the Telegram ID for a given username.
func (s *Service) GetTelegramIDByUsername(ctx context.Context, username string) (int64, error) {
	var sub Subscription

	result := s.db.WithContext(ctx).Where("username = ?", username).First(&sub)
	if result.Error != nil {
		if errors.Is(result.Error, gorm.ErrRecordNotFound) {
			return 0, ErrSubscriptionNotFound
		}

		return 0, fmt.Errorf("failed to find user by username: %w", result.Error)
	}

	return sub.TelegramID, nil
}

// GetTelegramIDsBatch returns a batch of unique Telegram IDs for active subscriptions eligible for broadcast.
// offset is the starting position, limit is the maximum number of IDs to return.
func (s *Service) GetTelegramIDsBatch(ctx context.Context, offset, limit int) ([]int64, error) {
	var ids []int64

	result := s.db.WithContext(ctx).
		Model(&Subscription{}).
		Where("telegram_id > 0 AND status = ?", string(SubscriptionStatusActive)).
		Distinct("telegram_id").
		Order("telegram_id ASC").
		Limit(limit).
		Offset(offset).
		Pluck("telegram_id", &ids)
	if result.Error != nil {
		return nil, fmt.Errorf("failed to get telegram IDs batch: %w", result.Error)
	}

	return ids, nil
}

// GetFilteredTelegramIDCount возвращает количество уникальных telegram_id с учётом фильтра.
func (s *Service) GetFilteredTelegramIDCount(ctx context.Context, filter BroadcastFilter) (int64, error) {
	var count int64

	q := applyBroadcastFilter(s.db.WithContext(ctx).Model(&Subscription{}), filter).
		Where("telegram_id > 0")
	result := q.Distinct("telegram_id").Count(&count)
	if result.Error != nil {
		return 0, fmt.Errorf("failed to get filtered telegram ID count: %w", result.Error)
	}

	return count, nil
}

// GetTotalTelegramIDCount returns the count of unique Telegram IDs for active subscriptions eligible for broadcast.
func (s *Service) GetTotalTelegramIDCount(ctx context.Context) (int64, error) {
	var count int64

	result := s.db.WithContext(ctx).
		Model(&Subscription{}).
		Where("telegram_id > 0 AND status = ?", string(SubscriptionStatusActive)).
		Distinct("telegram_id").
		Count(&count)
	if result.Error != nil {
		return 0, fmt.Errorf("failed to count telegram IDs: %w", result.Error)
	}

	return count, nil
}
