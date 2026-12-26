package calls

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

type DirectInvite struct {
	ID        string    `json:"id"`
	Creator   string    `json:"created_by"`
	ContextID string    `json:"context_id"`
	Kind      string    `json:"kind"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Reserve a direct invitation once. A timeout after OpenIM accepts a message
// cannot be distinguished from a lost request without an idempotency key.
func (r *Repository) ReserveDirectPush(ctx context.Context, item PushDelivery) (bool, error) {
	result, err := r.pool.Exec(ctx, `UPDATE video_call_push_outbox
		SET next_attempt_at='infinity',locked_until=NULL
		WHERE id=$1 AND call_id=$2 AND user_id=$3 AND attempts=$4
		  AND event_type='call.invite' AND delivered_at IS NULL
		  AND locked_until>now() AND next_attempt_at<=now()`,
		item.ID, item.CallID, item.RecipientUserID, item.Attempts)
	return err == nil && result.RowsAffected() == 1, err
}

// Validate the claimed row against the live room, rather than trusting its JSON.
func (r *Repository) DirectPushEligible(ctx context.Context, item PushDelivery, kind string) (bool, error) {
	if item.ContextType != Direct || item.RecipientGroupID != "" ||
		item.CreatorID == item.RecipientUserID ||
		item.ContextID != canonicalDirectContext(item.RecipientUserID, item.CreatorID) {
		return false, nil
	}
	var allowed bool
	err := r.pool.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM video_calls c
		JOIN video_call_events e ON e.call_id=c.id AND e.event_type='call.direct_media'
		JOIN users sender ON sender.id=c.created_by AND sender.status='active' AND sender.deleted_at IS NULL
		JOIN users receiver ON receiver.id=$3::uuid AND receiver.status='active' AND receiver.deleted_at IS NULL
		LEFT JOIN call_policies policy ON policy.context_type=c.context_type AND policy.context_id=c.context_id
		WHERE c.id=$1 AND c.created_by=$2 AND c.context_id=$4 AND c.context_type='direct'
		  AND c.status='active' AND c.created_at + interval '60 seconds' > now()
		  AND e.payload->>'kind'=$5 AND COALESCE(policy.call_notifications::text,'allow_all')='allow_all'
		  AND NOT EXISTS (SELECT 1 FROM video_call_participants p WHERE p.call_id=c.id AND p.user_id=$3)
	)`, item.CallID, item.CreatorID, item.RecipientUserID, item.ContextID, kind).Scan(&allowed)
	return allowed, err
}

// Only the intended recipient can discover fresh, unanswered direct rooms.
// A push preference is not changed and no notification is sent by this read.
func (r *Repository) PendingDirect(ctx context.Context, recipient string) ([]DirectInvite, error) {
	rows, err := r.pool.Query(ctx, `
		SELECT c.id::text, c.created_by::text, c.context_id, e.payload->>'kind',
		       c.created_at + interval '60 seconds'
		FROM video_calls c
		JOIN video_call_events e ON e.call_id=c.id AND e.event_type='call.direct_media'
		WHERE c.context_type='direct' AND c.status='active'
		  AND c.created_by<>$1::uuid AND $1::uuid::text=ANY(string_to_array(c.context_id, ':'))
		  AND c.created_at + interval '60 seconds' > now()
		  AND NOT EXISTS (SELECT 1 FROM video_call_participants p WHERE p.call_id=c.id AND p.user_id=$1::uuid)
		ORDER BY c.created_at DESC LIMIT 20`, recipient)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]DirectInvite, 0)
	for rows.Next() {
		var entry DirectInvite
		if err := rows.Scan(&entry.ID, &entry.Creator, &entry.ContextID, &entry.Kind, &entry.ExpiresAt); err != nil {
			return nil, err
		}
		result = append(result, entry)
	}
	return result, rows.Err()
}

func (r *Repository) DeclineDirect(ctx context.Context, callID, recipient string) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var creator, pair string
	err = tx.QueryRow(ctx, `
		SELECT created_by::text, context_id FROM video_calls
		WHERE id=$1 AND context_type='direct' AND status='active'
		  AND created_at + interval '60 seconds' > now()
		  AND EXISTS (SELECT 1 FROM video_call_events WHERE call_id=$1 AND event_type='call.direct_media')
		FOR UPDATE`, callID).Scan(&creator, &pair)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if creator == recipient || pair != canonicalDirectContext(creator, recipient) {
		return ErrPermission
	}
	var joined bool
	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM video_call_participants WHERE call_id=$1 AND user_id=$2)`, callID, recipient).Scan(&joined)
	if err != nil {
		return err
	}
	if joined {
		return ErrConflict
	}
	if _, err = tx.Exec(ctx, `UPDATE video_calls SET status='ended',ended_at=now() WHERE id=$1`, callID); err != nil {
		return err
	}
	if err = insertEvent(ctx, tx, callID, "call.declined", map[string]any{"declined_by": recipient}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
