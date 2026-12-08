package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/kereal/rs8kvn_bot/internal/logger"
	"github.com/kereal/rs8kvn_bot/internal/utils"

	"go.uber.org/zap"
)

// ReconcilePlanSubscriptions applies a plan's new node set to every active
// subscription of that plan. It is the DB-setup phase of the admin action
// PUT /admin/api/plans/{id}/nodes: for each subscription the shared
// transition table writes pending_add for nodes that entered the plan and
// pending_remove for nodes that left it (idempotent — a repeated call with the
// same node set writes nothing).
//
// The DB phase is must-succeed: its errors are returned to the caller so the
// handler can surface them. Materialising the VPN clients is best-effort —
// SyncSubscription failures are logged and the background SyncPendingNodes
// worker retries the pending rows with the usual backoff.
func (s *SyncService) ReconcilePlanSubscriptions(ctx context.Context, planID uint) error {
	subscriptionIDs, err := s.db.ListActiveSubscriptionIDsByPlan(ctx, planID)
	if err != nil {
		return fmt.Errorf("reconcile plan %d subscriptions: %w", planID, err)
	}

	if len(subscriptionIDs) == 0 {
		return nil
	}

	logger.Info("reconcile plan subscriptions started",
		zap.Uint("plan_id", planID),
		zap.Int("subscriptions", len(subscriptionIDs)))

	var setupErrs []error

	for _, subscriptionID := range subscriptionIDs {
		unlock, lockErr := s.lockSubscription(ctx, subscriptionID)
		if lockErr != nil {
			setupErrs = append(setupErrs, fmt.Errorf(
				"reconcile plan %d: acquire lock for subscription %d: %w", planID, subscriptionID, lockErr))

			if utils.IsCtxErr(lockErr) {
				return errors.Join(setupErrs...)
			}

			continue
		}

		reconcileErr := s.reconcilePlanNodesLocked(ctx, subscriptionID)
		unlock()

		if reconcileErr != nil {
			setupErrs = append(setupErrs, fmt.Errorf(
				"reconcile plan %d: subscription %d: %w", planID, subscriptionID, reconcileErr))

			if utils.IsCtxErr(reconcileErr) {
				return errors.Join(setupErrs...)
			}

			continue
		}

		// External-sync phase: best-effort. The pending rows are durable, so a
		// failure here only delays provisioning until the next worker pass.
		syncErr := s.SyncSubscription(ctx, subscriptionID)
		if syncErr != nil {
			logger.Warn("reconcile plan subscriptions: immediate sync failed, background will retry",
				zap.Uint("plan_id", planID),
				zap.Uint("subscription_id", subscriptionID),
				zap.Error(syncErr))
		}
	}

	logger.Info("reconcile plan subscriptions completed",
		zap.Uint("plan_id", planID),
		zap.Int("subscriptions", len(subscriptionIDs)),
		zap.Int("failed", len(setupErrs)))

	if len(setupErrs) > 0 {
		return errors.Join(setupErrs...)
	}

	return nil
}
