package database

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
)

// Guards of the "Broadcasts" screen (doc/specs/admin/06-broadcasts.md §5):
// draft editing, deletion and retry live only on status transitions,
// so every refusal is expressed as a sentinel error.

var (
	// ErrBroadcastInvalid — the broadcast draft failed field validation
	// (name, text, filters). Field details are in *BroadcastFieldError.
	ErrBroadcastInvalid = errors.New("broadcast draft is invalid")
	// ErrBroadcastLocked — the operation is forbidden by the broadcast's
	// current status (running cannot be edited or deleted, retry is only
	// for failed).
	ErrBroadcastLocked = errors.New("broadcast status does not allow the operation")
	// ErrBroadcastAudienceEmpty — the filter selected no recipients.
	ErrBroadcastAudienceEmpty = errors.New("broadcast audience is empty")
)

// BroadcastFieldError names a draft field that failed validation,
// so the HTTP layer returns details of the form {"name": "…"} (ADR-0002 P9).
type BroadcastFieldError struct {
	Field  string
	Reason string
}

func (e *BroadcastFieldError) Error() string {
	return "invalid broadcast draft: " + e.Field + ": " + e.Reason
}

// Unwrap links the field error with the ErrBroadcastInvalid sentinel.
func (e *BroadcastFieldError) Unwrap() error { return ErrBroadcastInvalid }

func invalidBroadcastField(field, reason string) error {
	return &BroadcastFieldError{Field: field, Reason: reason}
}

// BroadcastOverview — a broadcast card for the list and preview:
// the model plus flags computed from JSON fields (snapshot taken, error count).
type BroadcastOverview struct {
	Broadcast

	SnapshotTaken bool
	ErrorCount    int64
}

// ListBroadcastOverviews returns a page of broadcasts (id DESC — the
// history grows, newest on top) with the total count after filtering by
// status.
// status "" = no filter. SnapshotTaken/ErrorCount are computed from
// recipients_state/delivery_report of each row; corrupt JSON does not
// break the list — the fields simply stay zero.
func (s *Service) ListBroadcastOverviews(ctx context.Context, status string, limit, offset int) ([]BroadcastOverview, int64, error) {
	q := s.db.WithContext(ctx).Model(&Broadcast{})
	if status != "" {
		q = q.Where("status = ?", status)
	}

	var total int64
	err := q.Count(&total).Error
	if err != nil {
		return nil, 0, fmt.Errorf("count broadcasts: %w", err)
	}

	var rows []Broadcast
	err = q.Order("id DESC").Limit(limit).Offset(offset).Find(&rows).Error
	if err != nil {
		return nil, 0, fmt.Errorf("list broadcasts: %w", err)
	}

	overviews := make([]BroadcastOverview, 0, len(rows))
	for i := range rows {
		overview := BroadcastOverview{
			Broadcast:     rows[i],
			SnapshotTaken: BroadcastSnapshotTaken(&rows[i]),
		}

		report, reportErr := rows[i].ParseDeliveryReport()
		if reportErr == nil {
			overview.ErrorCount = int64(len(report.Errors))
		}
		overviews = append(overviews, overview)
	}

	return overviews, total, nil
}

// BroadcastSnapshotTaken reports whether the recipient list is frozen.
// The list and the detail page in the panel read the flag from here;
// otherwise they diverge: the detail page showed "snapshot not taken"
// even for a completed broadcast.
func BroadcastSnapshotTaken(b *Broadcast) bool {
	state, err := parseBroadcastRecipientState(b)
	if err != nil {
		return false
	}

	return state.Snapshot
}

// CountBroadcastAudience counts the filter's audience. The query reuses
// broadcastAudienceQuery — the same predicate as the recipient snapshot,
// so the preview in the panel cannot diverge from the actual broadcast.
func (s *Service) CountBroadcastAudience(ctx context.Context, f BroadcastFilter) (int64, error) {
	var count int64

	err := s.broadcastAudienceQuery(ctx, f).Distinct("telegram_id").Count(&count).Error
	if err != nil {
		return 0, fmt.Errorf("count broadcast audience: %w", err)
	}

	return count, nil
}

// ValidateBroadcastDraft checks the draft fields: name 1..255 characters,
// text 1..4096 characters (Telegram limit, the bot splits long text into
// chunks), filter values from the whitelist. A violation is a
// *BroadcastFieldError.
// (errors.Is → ErrBroadcastInvalid).
func ValidateBroadcastDraft(b *Broadcast) error {
	if b == nil {
		return fmt.Errorf("validate broadcast draft: %w", ErrBroadcastInvalid)
	}

	name := countRunes(b.Name)
	if name == 0 || name > 255 {
		return invalidBroadcastField("name", "название обязательно, не длиннее 255 символов")
	}

	textLen := countRunes(b.MessageText)
	if textLen == 0 || textLen > 4096 {
		return invalidBroadcastField("message_text", "текст обязателен, не длиннее 4096 символов")
	}

	_, err := ParseBroadcastFilter(b.Filters)
	if err != nil {
		return invalidBroadcastField("filters", "неизвестное значение фильтра")
	}

	return nil
}

// UpdateBroadcastDraft edits the draft: name, filters, message_text,
// planned_at, updated_at — and only while status = 'scheduled'. A running
// or finished broadcast cannot be edited (ErrBroadcastLocked).
// UpdateBroadcast does not fit here: it selects a different set of columns.
func (s *Service) UpdateBroadcastDraft(ctx context.Context, b *Broadcast) error {
	if b == nil || b.ID == 0 {
		return fmt.Errorf("update broadcast draft: %w", ErrBroadcastNotFound)
	}

	current, err := s.GetBroadcast(ctx, b.ID)
	if err != nil {
		return err
	}

	if current.Status != string(BroadcastStatusScheduled) {
		return fmt.Errorf("update broadcast draft %d (status %s): %w", b.ID, current.Status, ErrBroadcastLocked)
	}

	err = ValidateBroadcastDraft(b)
	if err != nil {
		return err
	}

	// The status condition is in the UPDATE itself, not only a pre-check:
	// ClaimBroadcast can atomically move the broadcast to running between
	// the read and the write. Without this gate, the edit would apply to an
	// already running campaign.
	result := s.db.WithContext(ctx).Model(&Broadcast{}).
		Where("id = ? AND status = ?", b.ID, string(BroadcastStatusScheduled)).
		Updates(map[string]any{
			"name":         b.Name,
			"filters":      b.Filters,
			"message_text": b.MessageText,
			"planned_at":   b.PlannedAt,
			"updated_at":   time.Now().UTC(),
		})
	if result.Error != nil {
		return fmt.Errorf("update broadcast draft: %w", result.Error)
	}

	if result.RowsAffected == 0 {
		return fmt.Errorf("update broadcast draft %d: %w", b.ID, ErrBroadcastLocked)
	}

	return nil
}

// DeleteBroadcast deletes the broadcast row. running cannot be deleted:
// the worker owns the campaign and writes its counters into it
// (ErrBroadcastLocked); completed and cancelled ones are deleted together
// with their report.
func (s *Service) DeleteBroadcast(ctx context.Context, id uint) error {
	if id == 0 {
		return fmt.Errorf("delete broadcast: %w", ErrBroadcastNotFound)
	}

	current, err := s.GetBroadcast(ctx, id)
	if err != nil {
		return err
	}

	if current.Status == string(BroadcastStatusRunning) {
		return fmt.Errorf("delete broadcast %d: %w", id, ErrBroadcastLocked)
	}

	// The `status <> 'running'` condition is in the DELETE itself, not only a
	// pre-check: ClaimBroadcast can move the broadcast to running between
	// the read and the delete, and the worker would then keep sending for a
	// deleted row.
	result := s.db.WithContext(ctx).
		Where("id = ? AND status <> ?", id, string(BroadcastStatusRunning)).
		Delete(&Broadcast{})
	if result.Error != nil {
		return fmt.Errorf("delete broadcast: %w", result.Error)
	}

	if result.RowsAffected == 0 {
		return ErrBroadcastNotFound
	}

	return nil
}

// ResetBroadcastRetry returns a failed broadcast to the schedule together
// with its failed recipients: without resetting the statuses
// ClaimBroadcastRecipients picks only pending ones, and the retry
// "sent nothing".
//
// Rules:
//   - only allowed for failed; any other terminal/current stage is
//     ErrBroadcastLocked;
//   - failed and stuck sending recipients → pending; LastError/Attempts are
//     reset and retry_at is cleared; the message and audience are not changed;
//   - a repeated retry of an already rescheduled broadcast (status=scheduled)
//     is a no-op success: applied=false, no duplicate deliveries appear.
//     The caller writes no audit: no re-scheduling actually happened.
//
// Everything happens in one transaction: the campaign and its JSON
// recipient snapshot change together or not at all.
func (s *Service) ResetBroadcastRetry(ctx context.Context, id uint, now time.Time) (bool, error) {
	if id == 0 {
		return false, fmt.Errorf("reset broadcast retry: %w", ErrBroadcastNotFound)
	}

	applied := false

	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var current Broadcast

		err := tx.First(&current, id).Error
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrBroadcastNotFound
			}

			return fmt.Errorf("load broadcast for retry: %w", err)
		}

		if current.Status == string(BroadcastStatusScheduled) {
			// Already rescheduled: a repeated call must neither reset nor
			// duplicate the recipients.
			return nil
		}

		if current.Status != string(BroadcastStatusFailed) {
			return fmt.Errorf("reset broadcast retry %d (status %s): %w", id, current.Status, ErrBroadcastLocked)
		}

		state, err := parseBroadcastRecipientState(&current)
		if err != nil {
			return err
		}

		for i := range state.Recipients {
			recipient := &state.Recipients[i]
			if recipient.Status != BroadcastRecipientFailed && recipient.Status != BroadcastRecipientSending {
				continue
			}

			recipient.Status = BroadcastRecipientPending
			recipient.LastError = ""
			recipient.Attempts = 0
			recipient.NextChunk = 0
			recipient.UpdatedAt = now
		}

		err = setBroadcastRecipientState(&current, state)
		if err != nil {
			return err
		}

		result := tx.Model(&Broadcast{}).Where("id = ?", id).Updates(map[string]any{
			"status":     string(BroadcastStatusScheduled),
			"retry_at":   nil,
			"updated_at": now.UTC(),
			// Delivery counters are not reset: they are the actual history of the
			// campaign, and the retry only adds new outcomes to it.
			"recipients_state": current.RecipientsState,
		})
		if result.Error != nil {
			return fmt.Errorf("reset broadcast retry: %w", result.Error)
		}

		applied = true

		return nil
	})
	if err != nil {
		return false, err
	}

	return applied, nil
}

// countRunes — the length of a string in characters (Telegram limits are
// counted in characters, not bytes).
func countRunes(s string) int { return len([]rune(s)) }
