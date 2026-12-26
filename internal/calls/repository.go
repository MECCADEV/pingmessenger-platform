package calls

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNotFound      = errors.New("call not found")
	ErrConflict      = errors.New("call conflict")
	ErrCapacity      = errors.New("call participant limit reached")
	ErrNotMember     = errors.New("not a call member")
	ErrPermission    = errors.New("call permission denied")
	ErrPassword      = errors.New("invalid call password")
	ErrRequestExists = errors.New("permission request already pending")
)

type Repository struct{ pool *pgxpool.Pool }

type PushDelivery struct {
	ID               int64
	CallID           string
	CreatorID        string
	ContextType      ContextType
	ContextID        string
	RecipientUserID  string
	RecipientGroupID string
	Payload          map[string]any
	Attempts         int
}

func NewRepository(pool *pgxpool.Pool) *Repository { return &Repository{pool: pool} }

func (r *Repository) CreateCommunity(ctx context.Context, userID, name string) (string, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	var id string
	if err = tx.QueryRow(ctx, `INSERT INTO communities(name,created_by) VALUES($1,$2) RETURNING id::text`, name, userID).Scan(&id); err != nil {
		return "", err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO community_members(community_id,user_id,role,can_start_calls,can_remove_participants) VALUES($1,$2,'owner',true,true)`, id, userID); err != nil {
		return "", err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO call_policies(context_type,context_id) VALUES('community',$1) ON CONFLICT DO NOTHING`, id); err != nil {
		return "", err
	}
	return id, tx.Commit(ctx)
}

func (r *Repository) PutCommunityMember(ctx context.Context, communityID, actorID, userID string, role MemberRole) error {
	if role.Role != "admin" && role.Role != "moderator" && role.Role != "member" {
		return fmt.Errorf("invalid community member role")
	}
	var actorRole string
	err := r.pool.QueryRow(ctx, `SELECT role FROM community_members WHERE community_id=$1 AND user_id=$2`, communityID, actorID).Scan(&actorRole)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrPermission
	}
	if err != nil {
		return err
	}
	if actorRole != "owner" && actorRole != "admin" {
		return ErrPermission
	}
	_, err = r.pool.Exec(ctx, `INSERT INTO community_members(community_id,user_id,role,can_start_calls,can_remove_participants)
		VALUES($1,$2,$3,$4,$5) ON CONFLICT(community_id,user_id) DO UPDATE SET role=EXCLUDED.role,
		can_start_calls=EXCLUDED.can_start_calls,can_remove_participants=EXCLUDED.can_remove_participants`, communityID, userID, role.Role, role.CanStartCalls, role.CanRemoveParticipants)
	return err
}

func (r *Repository) DeleteCommunityMember(ctx context.Context, communityID, actorID, userID string) error {
	var actorRole string
	err := r.pool.QueryRow(ctx, `SELECT role FROM community_members WHERE community_id=$1 AND user_id=$2`, communityID, actorID).Scan(&actorRole)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrPermission
	}
	if err != nil {
		return err
	}
	if actorRole != "owner" && actorRole != "admin" {
		return ErrPermission
	}
	if userID == actorID {
		return ErrPermission
	}
	_, err = r.pool.Exec(ctx, `DELETE FROM community_members WHERE community_id=$1 AND user_id=$2 AND role <> 'owner'`, communityID, userID)
	return err
}

func (r *Repository) CommunityRole(ctx context.Context, communityID, userID string) (MemberRole, bool, error) {
	var role MemberRole
	err := r.pool.QueryRow(ctx, `SELECT role,can_start_calls,can_remove_participants FROM community_members WHERE community_id=$1 AND user_id=$2`, communityID, userID).Scan(&role.Role, &role.CanStartCalls, &role.CanRemoveParticipants)
	if errors.Is(err, pgx.ErrNoRows) {
		return MemberRole{}, false, nil
	}
	return role, err == nil, err
}

func (r *Repository) Create(ctx context.Context, creator string, typ ContextType, contextID, passwordHash string) (*Call, error) {
	return r.CreateWithMedia(ctx, creator, typ, contextID, passwordHash, "")
}

func (r *Repository) CreateWithMedia(ctx context.Context, creator string, typ ContextType, contextID, passwordHash, media string) (*Call, error) {
	if media != "" && (typ != Direct || (media != "voice" && media != "video")) {
		return nil, ErrConflict
	}
	if typ != Direct && typ != Group && typ != Community {
		return nil, fmt.Errorf("invalid call context")
	}
	if typ == Direct {
		contextID = canonicalDirectContext(contextID, creator)
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	roomName := "pm_" + uuid.NewString()
	call := new(Call)
	err = tx.QueryRow(ctx, `INSERT INTO video_calls(context_type,context_id,room_name,created_by,password_hash)
		VALUES($1,$2,$3,$4,NULLIF($5,'')) RETURNING id::text,context_type,context_id,room_name,status,created_by::text,participant_limit,version,created_at,ended_at`, typ, contextID, roomName, creator, passwordHash).Scan(&call.ID, &call.ContextType, &call.ContextID, &call.RoomName, &call.Status, &call.CreatedBy, &call.ParticipantLimit, &call.Version, &call.CreatedAt, &call.EndedAt)
	if err != nil {
		return nil, err
	}
	if _, err = tx.Exec(ctx, `INSERT INTO video_call_participants(call_id,user_id,state) VALUES($1,$2,'left')`, call.ID, creator); err != nil {
		return nil, err
	}
	if media != "" {
		if err = insertEvent(ctx, tx, call.ID, "call.direct_media", map[string]any{"kind": media}); err != nil {
			return nil, err
		}
	}
	if err = enqueueCallInvites(ctx, tx, call, media); err != nil {
		return nil, err
	}
	if err = insertEvent(ctx, tx, call.ID, "call.created", map[string]any{"created_by": creator, "context_type": typ, "context_id": contextID}); err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	return call, nil
}

func enqueueCallInvites(ctx context.Context, tx pgx.Tx, call *Call, media string) error {
	var mode string
	fallback := "deny_all"
	if call.ContextType == Direct && media != "" {
		fallback = "allow_all"
	}
	err := tx.QueryRow(ctx, `SELECT COALESCE((SELECT call_notifications::text FROM call_policies WHERE context_type=$1 AND context_id=$2),$3)`, call.ContextType, call.ContextID, fallback).Scan(&mode)
	if err != nil || mode != "allow_all" {
		return err
	}
	data, err := json.Marshal(map[string]any{"call_id": call.ID, "context_type": call.ContextType, "context_id": call.ContextID, "room_name": call.RoomName})
	if err != nil {
		return err
	}
	switch call.ContextType {
	case Direct:
		if media != "" {
			data, err = json.Marshal(map[string]any{"call_id": call.ID, "kind": media})
			if err != nil {
				return err
			}
		}
		for _, recipient := range strings.Split(call.ContextID, ":") {
			if recipient == call.CreatedBy {
				continue
			}
			if _, err = tx.Exec(ctx, `INSERT INTO video_call_push_outbox(call_id,user_id,event_type,payload) VALUES($1,$2,'call.invite',$3) ON CONFLICT DO NOTHING`, call.ID, recipient, data); err != nil {
				return err
			}
		}
	case Group:
		_, err = tx.Exec(ctx, `INSERT INTO video_call_push_outbox(call_id,recipient_group_id,event_type,payload) VALUES($1,$2,'call.invite',$3) ON CONFLICT DO NOTHING`, call.ID, call.ContextID, data)
	case Community:
		_, err = tx.Exec(ctx, `INSERT INTO video_call_push_outbox(call_id,user_id,event_type,payload) SELECT $1,user_id,'call.invite',$3 FROM community_members WHERE community_id=$2 AND user_id<>$4 ON CONFLICT DO NOTHING`, call.ID, call.ContextID, data, call.CreatedBy)
	}
	return err
}

func canonicalDirectContext(peerID, userID string) string {
	if peerID > userID {
		peerID, userID = userID, peerID
	}
	return peerID + ":" + userID
}

func (r *Repository) Get(ctx context.Context, id string) (*Call, error) {
	call := new(Call)
	err := r.pool.QueryRow(ctx, `SELECT id::text,context_type,context_id,room_name,status,created_by::text,participant_limit,version,created_at,ended_at FROM video_calls WHERE id=$1`, id).Scan(&call.ID, &call.ContextType, &call.ContextID, &call.RoomName, &call.Status, &call.CreatedBy, &call.ParticipantLimit, &call.Version, &call.CreatedAt, &call.EndedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return call, err
}

func (r *Repository) ByRoom(ctx context.Context, room string) (*Call, error) {
	call := new(Call)
	err := r.pool.QueryRow(ctx, `SELECT id::text,context_type,context_id,room_name,status,created_by::text,participant_limit,version,created_at,ended_at FROM video_calls WHERE room_name=$1`, room).Scan(&call.ID, &call.ContextType, &call.ContextID, &call.RoomName, &call.Status, &call.CreatedBy, &call.ParticipantLimit, &call.Version, &call.CreatedAt, &call.EndedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return call, err
}

func (r *Repository) List(ctx context.Context, typ ContextType, contextID string, limit int) ([]*Call, error) {
	if limit < 1 || limit > 100 {
		limit = 20
	}
	rows, err := r.pool.Query(ctx, `SELECT id::text,context_type,context_id,room_name,status,created_by::text,participant_limit,version,created_at,ended_at FROM video_calls WHERE context_type=$1 AND context_id=$2 ORDER BY created_at DESC LIMIT $3`, typ, contextID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []*Call
	for rows.Next() {
		call := new(Call)
		if err = rows.Scan(&call.ID, &call.ContextType, &call.ContextID, &call.RoomName, &call.Status, &call.CreatedBy, &call.ParticipantLimit, &call.Version, &call.CreatedAt, &call.EndedAt); err != nil {
			return nil, err
		}
		result = append(result, call)
	}
	return result, rows.Err()
}

func (r *Repository) IsParticipant(ctx context.Context, callID, userID string) (bool, error) {
	var ok bool
	err := r.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM video_call_participants WHERE call_id=$1 AND user_id=$2 AND state <> 'removed')`, callID, userID).Scan(&ok)
	return ok, err
}

func (r *Repository) Join(ctx context.Context, callID, userID string, passwordOK bool, maxVideo, maxScreen int, screenEnabled bool) (*Participant, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	call := new(Call)
	var passwordHash string
	err = tx.QueryRow(ctx, `SELECT id::text,context_type,context_id,room_name,status,created_by::text,participant_limit,version,created_at,ended_at,COALESCE(password_hash,'') FROM video_calls WHERE id=$1 FOR UPDATE`, callID).Scan(&call.ID, &call.ContextType, &call.ContextID, &call.RoomName, &call.Status, &call.CreatedBy, &call.ParticipantLimit, &call.Version, &call.CreatedAt, &call.EndedAt, &passwordHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if call.Status != "active" {
		return nil, ErrNotFound
	}
	if passwordHash != "" && !passwordOK {
		return nil, ErrPassword
	}
	var existing Participant
	stateChanged := false
	err = tx.QueryRow(ctx, `SELECT call_id::text,user_id::text,state,can_publish_video,can_share_screen,joined_at FROM video_call_participants WHERE call_id=$1 AND user_id=$2`, callID, userID).Scan(&existing.CallID, &existing.UserID, &existing.State, &existing.CanPublishVideo, &existing.CanShareScreen, &existing.JoinedAt)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if errors.Is(err, pgx.ErrNoRows) {
		if call.ContextType == Direct && userID != call.CreatedBy {
			var expired bool
			err = tx.QueryRow(ctx, `SELECT created_at + interval '60 seconds' <= clock_timestamp()
				AND EXISTS (SELECT 1 FROM video_call_events WHERE call_id=$1 AND event_type='call.direct_media')
				FROM video_calls WHERE id=$1`, callID).Scan(&expired)
			if err != nil {
				return nil, err
			}
			if expired {
				return nil, ErrNotFound
			}
		}
		var count int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM video_call_participants WHERE call_id=$1 AND state='joined'`, callID).Scan(&count); err != nil {
			return nil, err
		}
		if count >= call.ParticipantLimit {
			return nil, ErrCapacity
		}
		var videos int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM video_call_participants WHERE call_id=$1 AND state='joined' AND can_publish_video`, callID).Scan(&videos); err != nil {
			return nil, err
		}
		var screens int
		if err = tx.QueryRow(ctx, `SELECT count(*) FROM video_call_participants WHERE call_id=$1 AND state='joined' AND can_share_screen`, callID).Scan(&screens); err != nil {
			return nil, err
		}
		if _, err = tx.Exec(ctx, `INSERT INTO video_call_participants(call_id,user_id,state,can_publish_video,can_share_screen,joined_at) VALUES($1,$2,'joined',$3,$4,now())`, callID, userID, videos < maxVideo, screenEnabled && screens < maxScreen); err != nil {
			return nil, err
		}
		stateChanged = true
	} else {
		if existing.State == "removed" {
			return nil, ErrPermission
		}
		if existing.State != "joined" {
			var count int
			if err = tx.QueryRow(ctx, `SELECT count(*) FROM video_call_participants WHERE call_id=$1 AND state='joined'`, callID).Scan(&count); err != nil {
				return nil, err
			}
			if count >= call.ParticipantLimit {
				return nil, ErrCapacity
			}
			var videos, screens int
			if err = tx.QueryRow(ctx, `SELECT count(*) FILTER (WHERE can_publish_video),count(*) FILTER (WHERE can_share_screen) FROM video_call_participants WHERE call_id=$1 AND state='joined'`, callID).Scan(&videos, &screens); err != nil {
				return nil, err
			}
			if _, err = tx.Exec(ctx, `UPDATE video_call_participants SET state='joined',can_publish_video=$3,can_share_screen=$4,joined_at=now(),updated_at=now() WHERE call_id=$1 AND user_id=$2`, callID, userID, videos < maxVideo, screenEnabled && screens < maxScreen); err != nil {
				return nil, err
			}
			stateChanged = true
		}
	}
	if stateChanged {
		err = insertEvent(ctx, tx, callID, "participant.joined", map[string]any{"user_id": userID})
	}
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	var p Participant
	err = r.pool.QueryRow(ctx, `SELECT call_id::text,user_id::text,state,can_publish_video,can_share_screen,joined_at FROM video_call_participants WHERE call_id=$1 AND user_id=$2`, callID, userID).Scan(&p.CallID, &p.UserID, &p.State, &p.CanPublishVideo, &p.CanShareScreen, &p.JoinedAt)
	return &p, err
}

func (r *Repository) Leave(ctx context.Context, callID, userID string, removed bool) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	state := "left"
	event := "participant.left"
	if removed {
		state = "removed"
		event = "participant.removed"
	}
	result, err := tx.Exec(ctx, `UPDATE video_call_participants SET state=$3,can_publish_video=false,can_share_screen=false,updated_at=now() WHERE call_id=$1 AND user_id=$2 AND state='joined'`, callID, userID, state)
	if err != nil {
		return err
	}
	if result.RowsAffected() == 0 {
		return ErrNotMember
	}
	if err = insertEvent(ctx, tx, callID, event, map[string]any{"user_id": userID}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *Repository) End(ctx context.Context, callID string, actorID string) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var creator string
	err = tx.QueryRow(ctx, `SELECT created_by::text FROM video_calls WHERE id=$1 AND status='active' FOR UPDATE`, callID).Scan(&creator)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if creator != actorID {
		return ErrPermission
	}
	if _, err = tx.Exec(ctx, `UPDATE video_calls SET status='ended',ended_at=now() WHERE id=$1`, callID); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, `UPDATE video_call_participants SET state='left',can_publish_video=false,can_share_screen=false,updated_at=now() WHERE call_id=$1 AND state='joined'`, callID); err != nil {
		return err
	}
	if err = insertEvent(ctx, tx, callID, "call.ended", map[string]any{"ended_by": actorID}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (r *Repository) Policy(ctx context.Context, typ ContextType, contextID string) (*Policy, error) {
	p := new(Policy)
	err := r.pool.QueryRow(ctx, `SELECT context_type,context_id,message_notifications,call_notifications,screen_share_enabled,max_parallel_video,max_parallel_screenshare,allow_participant_removal,version,updated_at FROM call_policies WHERE context_type=$1 AND context_id=$2`, typ, contextID).Scan(&p.ContextType, &p.ContextID, &p.MessageNotifications, &p.CallNotifications, &p.ScreenShareEnabled, &p.MaxParallelVideo, &p.MaxParallelScreenShare, &p.AllowParticipantRemoval, &p.Version, &p.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		p.ContextType, p.ContextID = typ, contextID
		p.MessageNotifications, p.CallNotifications = "none", "deny_all"
		p.MaxParallelVideo, p.MaxParallelScreenShare = 4, 1
		return p, nil
	}
	return p, err
}

func (r *Repository) PutPolicy(ctx context.Context, userID string, typ ContextType, contextID string, in PolicyInput) (*Policy, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `INSERT INTO call_policies(context_type,context_id) VALUES($1,$2) ON CONFLICT DO NOTHING`, typ, contextID); err != nil {
		return nil, err
	}
	old := new(Policy)
	err = tx.QueryRow(ctx, `SELECT context_type,context_id,message_notifications,call_notifications,screen_share_enabled,max_parallel_video,max_parallel_screenshare,allow_participant_removal,version,updated_at FROM call_policies WHERE context_type=$1 AND context_id=$2 FOR UPDATE`, typ, contextID).Scan(&old.ContextType, &old.ContextID, &old.MessageNotifications, &old.CallNotifications, &old.ScreenShareEnabled, &old.MaxParallelVideo, &old.MaxParallelScreenShare, &old.AllowParticipantRemoval, &old.Version, &old.UpdatedAt)
	if err != nil {
		return nil, err
	}
	message, callNotif := old.MessageNotifications, old.CallNotifications
	share, video, screens, remove := old.ScreenShareEnabled, old.MaxParallelVideo, old.MaxParallelScreenShare, old.AllowParticipantRemoval
	if in.MessageNotifications != nil {
		message = *in.MessageNotifications
	}
	if in.CallNotifications != nil {
		callNotif = *in.CallNotifications
	}
	if in.ScreenShareEnabled != nil {
		share = *in.ScreenShareEnabled
	}
	if in.MaxParallelVideo != nil {
		video = *in.MaxParallelVideo
	}
	if in.MaxParallelScreenShare != nil {
		screens = *in.MaxParallelScreenShare
	}
	if in.AllowParticipantRemoval != nil {
		remove = *in.AllowParticipantRemoval
	}
	if (message != "mute_all" && message != "none" && message != "mentions") || (callNotif != "allow_all" && callNotif != "deny_all") || video < 0 || video > 100 || screens < 0 || screens > 100 {
		return nil, fmt.Errorf("invalid call policy")
	}
	updated := new(Policy)
	err = tx.QueryRow(ctx, `UPDATE call_policies SET message_notifications=$3,call_notifications=$4,screen_share_enabled=$5,max_parallel_video=$6,max_parallel_screenshare=$7,allow_participant_removal=$8,updated_by=$9,version=version+1,updated_at=now() WHERE context_type=$1 AND context_id=$2 RETURNING context_type,context_id,message_notifications,call_notifications,screen_share_enabled,max_parallel_video,max_parallel_screenshare,allow_participant_removal,version,updated_at`, typ, contextID, message, callNotif, share, video, screens, remove, userID).Scan(&updated.ContextType, &updated.ContextID, &updated.MessageNotifications, &updated.CallNotifications, &updated.ScreenShareEnabled, &updated.MaxParallelVideo, &updated.MaxParallelScreenShare, &updated.AllowParticipantRemoval, &updated.Version, &updated.UpdatedAt)
	if err != nil {
		return nil, err
	}
	if err = emitPolicyUpdateTx(ctx, tx, typ, contextID, updated); err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	return updated, nil
}

func (r *Repository) EmitPolicyUpdate(ctx context.Context, typ ContextType, contextID string, policy *Policy) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err = emitPolicyUpdateTx(ctx, tx, typ, contextID, policy); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func emitPolicyUpdateTx(ctx context.Context, tx pgx.Tx, typ ContextType, contextID string, policy *Policy) error {
	rows, err := tx.Query(ctx, `SELECT id::text FROM video_calls WHERE context_type=$1 AND context_id=$2 AND status='active' FOR UPDATE`, typ, contextID)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, id := range ids {
		if err = insertEvent(ctx, tx, id, "call.settings.updated", map[string]any{"policy": policy}); err != nil {
			return err
		}
	}
	return nil
}

func (r *Repository) CreatePermissionRequest(ctx context.Context, callID, userID, capability string) (*PermissionRequest, error) {
	if capability != "video" && capability != "screen_share" {
		return nil, fmt.Errorf("invalid capability")
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var state string
	if err = tx.QueryRow(ctx, `SELECT state FROM video_call_participants WHERE call_id=$1 AND user_id=$2`, callID, userID).Scan(&state); errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotMember
	}
	if err != nil {
		return nil, err
	}
	if state != "joined" {
		return nil, ErrNotMember
	}
	p := new(PermissionRequest)
	err = tx.QueryRow(ctx, `INSERT INTO video_call_permission_requests(call_id,user_id,capability) VALUES($1,$2,$3) RETURNING id::text,call_id::text,user_id::text,capability,status,COALESCE(reviewed_by::text,''),created_at,reviewed_at`, callID, userID, capability).Scan(&p.ID, &p.CallID, &p.UserID, &p.Capability, &p.Status, &p.ReviewedBy, &p.CreatedAt, &p.ReviewedAt)
	if isUniqueViolation(err) {
		return nil, ErrRequestExists
	}
	if err != nil {
		return nil, err
	}
	if err = insertEvent(ctx, tx, callID, "permission.requested", map[string]any{"request_id": p.ID, "user_id": userID, "capability": capability}); err != nil {
		return nil, err
	}
	return p, tx.Commit(ctx)
}

func (r *Repository) ResolvePermission(ctx context.Context, callID, requestID, reviewer, decision string) (*PermissionRequest, error) {
	if decision != "approved" && decision != "denied" {
		return nil, fmt.Errorf("invalid permission decision")
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var typ ContextType
	var contextID string
	if err = tx.QueryRow(ctx, `SELECT context_type,context_id FROM video_calls WHERE id=$1 FOR UPDATE`, callID).Scan(&typ, &contextID); err != nil {
		return nil, err
	}
	p := new(PermissionRequest)
	err = tx.QueryRow(ctx, `UPDATE video_call_permission_requests SET status=$3,reviewed_by=$4,reviewed_at=now() WHERE id=$1 AND call_id=$2 AND status='pending' RETURNING id::text,call_id::text,user_id::text,capability,status,reviewed_by::text,created_at,reviewed_at`, requestID, callID, decision, reviewer).Scan(&p.ID, &p.CallID, &p.UserID, &p.Capability, &p.Status, &p.ReviewedBy, &p.CreatedAt, &p.ReviewedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if decision == "approved" {
		policy, policyErr := r.Policy(ctx, typ, contextID)
		if policyErr != nil {
			return nil, policyErr
		}
		columnLimit := policy.MaxParallelVideo
		if p.Capability == "screen_share" {
			columnLimit = policy.MaxParallelScreenShare
			if !policy.ScreenShareEnabled {
				return nil, ErrPermission
			}
		}
		column := "can_publish_video"
		if p.Capability == "screen_share" {
			column = "can_share_screen"
		}
		var active int
		if err = tx.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM video_call_participants WHERE call_id=$1 AND state='joined' AND %s`, column), callID).Scan(&active); err != nil {
			return nil, err
		}
		if active >= columnLimit {
			return nil, ErrCapacity
		}
		if _, err = tx.Exec(ctx, fmt.Sprintf(`UPDATE video_call_participants SET %s=true,updated_at=now() WHERE call_id=$1 AND user_id=$2`, column), callID, p.UserID); err != nil {
			return nil, err
		}
	}
	if err = insertEvent(ctx, tx, callID, "permission."+decision, map[string]any{"request_id": p.ID, "user_id": p.UserID, "capability": p.Capability}); err != nil {
		return nil, err
	}
	if err = tx.Commit(ctx); err != nil {
		return nil, err
	}
	return p, nil
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func (r *Repository) Events(ctx context.Context, callID string, after int64, limit int) ([]Event, error) {
	if limit < 1 || limit > 500 {
		limit = 100
	}
	rows, err := r.pool.Query(ctx, `SELECT id,call_id::text,call_version,event_type,payload,created_at FROM video_call_events WHERE call_id=$1 AND id>$2 ORDER BY id LIMIT $3`, callID, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Event, 0)
	for rows.Next() {
		var e Event
		var payload []byte
		if err = rows.Scan(&e.ID, &e.CallID, &e.Version, &e.Type, &payload, &e.CreatedAt); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(payload, &e.Payload); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func insertEvent(ctx context.Context, tx pgx.Tx, callID, typ string, payload map[string]any) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	var version int64
	if err = tx.QueryRow(ctx, `UPDATE video_calls SET version=version+1 WHERE id=$1 RETURNING version`, callID).Scan(&version); err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO video_call_events(call_id,call_version,event_type,payload) VALUES($1,$2,$3,$4)`, callID, version, typ, data)
	return err
}

func (r *Repository) PushRecipients(ctx context.Context, callID string) ([]string, error) {
	rows, err := r.pool.Query(ctx, `SELECT user_id::text FROM video_call_participants WHERE call_id=$1 AND state IN ('joined','left')`, callID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (r *Repository) CountActive(ctx context.Context, callID string) (int, error) {
	var count int
	err := r.pool.QueryRow(ctx, `SELECT count(*) FROM video_call_participants WHERE call_id=$1 AND state='joined'`, callID).Scan(&count)
	return count, err
}

func (r *Repository) Participants(ctx context.Context, callID string) ([]Participant, error) {
	rows, err := r.pool.Query(ctx, `SELECT call_id::text,user_id::text,state,can_publish_video,can_share_screen,joined_at FROM video_call_participants WHERE call_id=$1 ORDER BY joined_at NULLS LAST,user_id`, callID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]Participant, 0)
	for rows.Next() {
		var p Participant
		if err = rows.Scan(&p.CallID, &p.UserID, &p.State, &p.CanPublishVideo, &p.CanShareScreen, &p.JoinedAt); err != nil {
			return nil, err
		}
		items = append(items, p)
	}
	return items, rows.Err()
}

func (r *Repository) PermissionRequests(ctx context.Context, callID string) ([]PermissionRequest, error) {
	rows, err := r.pool.Query(ctx, `SELECT id::text,call_id::text,user_id::text,capability,status,COALESCE(reviewed_by::text,''),created_at,reviewed_at FROM video_call_permission_requests WHERE call_id=$1 ORDER BY created_at`, callID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]PermissionRequest, 0)
	for rows.Next() {
		var p PermissionRequest
		if err = rows.Scan(&p.ID, &p.CallID, &p.UserID, &p.Capability, &p.Status, &p.ReviewedBy, &p.CreatedAt, &p.ReviewedAt); err != nil {
			return nil, err
		}
		items = append(items, p)
	}
	return items, rows.Err()
}

func (r *Repository) UpdateCallParticipant(ctx context.Context, callID, userID string, state string) error {
	_, err := r.pool.Exec(ctx, `UPDATE video_call_participants SET state=$3,updated_at=now() WHERE call_id=$1 AND user_id=$2`, callID, userID, state)
	return err
}

func (r *Repository) ApplyLiveKitEvent(ctx context.Context, eventID, callID, eventType, identity string, createdAt time.Time) error {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if eventID == "" {
		return fmt.Errorf("LiveKit event ID is required")
	}
	var inserted string
	err = tx.QueryRow(ctx, `INSERT INTO video_call_webhook_events(event_id,call_id,event_type,created_at) VALUES($1,$2,$3,$4) ON CONFLICT(event_id) DO NOTHING RETURNING event_id`, eventID, callID, eventType, createdAt).Scan(&inserted)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var callStatus string
	if err = tx.QueryRow(ctx, `SELECT status::text FROM video_calls WHERE id=$1 FOR UPDATE`, callID).Scan(&callStatus); err != nil {
		return err
	}
	if callStatus != "active" && eventType != "room_finished" {
		return tx.Commit(ctx)
	}
	switch eventType {
	case "participant_joined", "participant_left":
		state := "joined"
		if eventType == "participant_left" {
			state = "left"
		}
		var currentState string
		var webhookAt *time.Time
		if err = tx.QueryRow(ctx, `SELECT state,webhook_updated_at FROM video_call_participants WHERE call_id=$1 AND user_id=$2 FOR UPDATE`, callID, identity).Scan(&currentState, &webhookAt); err != nil {
			return err
		}
		if webhookAt != nil && webhookAt.After(createdAt) {
			return tx.Commit(ctx)
		}
		if _, err = tx.Exec(ctx, `UPDATE video_call_participants SET state=$3,webhook_updated_at=$4,updated_at=now() WHERE call_id=$1 AND user_id=$2`, callID, identity, state, createdAt); err != nil {
			return err
		}
		if currentState != state {
			if err = insertEvent(ctx, tx, callID, "participant."+state, map[string]any{"user_id": identity, "source": "livekit"}); err != nil {
				return err
			}
		}
	case "room_finished":
		result, updateErr := tx.Exec(ctx, `UPDATE video_calls SET status='ended',ended_at=COALESCE(ended_at,$2) WHERE id=$1 AND status='active'`, callID, createdAt)
		if updateErr != nil {
			return updateErr
		}
		if result.RowsAffected() > 0 {
			if _, err = tx.Exec(ctx, `UPDATE video_call_participants SET state='left',can_publish_video=false,can_share_screen=false,updated_at=now() WHERE call_id=$1 AND state='joined'`, callID); err != nil {
				return err
			}
			if err = insertEvent(ctx, tx, callID, "call.ended", map[string]any{"source": "livekit"}); err != nil {
				return err
			}
		}
	}
	return tx.Commit(ctx)
}

func (r *Repository) PendingPermission(ctx context.Context, callID, userID, capability string) (bool, error) {
	var exists bool
	err := r.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM video_call_permission_requests WHERE call_id=$1 AND user_id=$2 AND capability=$3 AND status='pending')`, callID, userID, capability).Scan(&exists)
	if exists {
		return true, ErrRequestExists
	}
	return false, err
}

func (r *Repository) Participant(ctx context.Context, callID, userID string) (*Participant, error) {
	p := new(Participant)
	err := r.pool.QueryRow(ctx, `SELECT call_id::text,user_id::text,state,can_publish_video,can_share_screen,joined_at FROM video_call_participants WHERE call_id=$1 AND user_id=$2`, callID, userID).Scan(&p.CallID, &p.UserID, &p.State, &p.CanPublishVideo, &p.CanShareScreen, &p.JoinedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotMember
	}
	return p, err
}

func (r *Repository) CallPasswordHash(ctx context.Context, id string) (string, error) {
	var value string
	err := r.pool.QueryRow(ctx, `SELECT COALESCE(password_hash,'') FROM video_calls WHERE id=$1`, id).Scan(&value)
	return value, err
}

func (r *Repository) PutOutbox(ctx context.Context, callID, userID, typ string, payload []byte) error {
	_, err := r.pool.Exec(ctx, `INSERT INTO video_call_push_outbox(call_id,user_id,event_type,payload) VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, callID, userID, typ, payload)
	return err
}

func (r *Repository) ClaimPushBatch(ctx context.Context, limit int) ([]PushDelivery, error) {
	if limit < 1 || limit > 100 {
		limit = 50
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `SELECT o.id,o.call_id::text,c.created_by::text,c.context_type,c.context_id,COALESCE(o.user_id::text,''),COALESCE(o.recipient_group_id,''),o.payload,o.attempts FROM video_call_push_outbox o JOIN video_calls c ON c.id=o.call_id WHERE o.delivered_at IS NULL AND (c.context_type<>'direct' OR o.attempts<3) AND o.next_attempt_at<=now() AND (o.locked_until IS NULL OR o.locked_until<now()) ORDER BY o.id FOR UPDATE OF o SKIP LOCKED LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	items := make([]PushDelivery, 0)
	for rows.Next() {
		var item PushDelivery
		var payload []byte
		if err = rows.Scan(&item.ID, &item.CallID, &item.CreatorID, &item.ContextType, &item.ContextID, &item.RecipientUserID, &item.RecipientGroupID, &payload, &item.Attempts); err != nil {
			rows.Close()
			return nil, err
		}
		if err = json.Unmarshal(payload, &item.Payload); err != nil {
			rows.Close()
			return nil, err
		}
		items = append(items, item)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	for i := range items {
		if _, err = tx.Exec(ctx, `UPDATE video_call_push_outbox SET locked_until=now()+interval '45 seconds',attempts=attempts+1 WHERE id=$1`, items[i].ID); err != nil {
			return nil, err
		}
		items[i].Attempts++
	}
	return items, tx.Commit(ctx)
}

func (r *Repository) FinishPush(ctx context.Context, id int64, deliveryErr error) error {
	if deliveryErr == nil {
		_, err := r.pool.Exec(ctx, `UPDATE video_call_push_outbox SET delivered_at=now(),locked_until=NULL WHERE id=$1`, id)
		return err
	}
	_, err := r.pool.Exec(ctx, `UPDATE video_call_push_outbox SET next_attempt_at=now()+make_interval(secs=>LEAST(300,POWER(2,LEAST(attempts,8))::int)),locked_until=NULL WHERE id=$1`, id)
	return err
}

func (r *Repository) Now() time.Time { return time.Now().UTC() }
