package httpapi

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"pingmessenger/internal/auth"
	"pingmessenger/internal/calls"
	"pingmessenger/internal/notifications"
	"pingmessenger/internal/openim"
)

type directPushFixture struct {
	openim.Client
	friend   string
	blocked  string
	messages []*openim.SendCustomMessageRequest
	failure  error
}

func (f *directPushFixture) ListFriendIDs(context.Context, *openim.ListFriendIDsRequest) ([]string, error) {
	return []string{f.friend}, nil
}

func (f *directPushFixture) IsBlocked(_ context.Context, owner, _ string) (bool, error) {
	return owner == f.blocked, nil
}

func (f *directPushFixture) SendCustomMessage(_ context.Context, req *openim.SendCustomMessageRequest) (*openim.SendCustomMessageResponse, error) {
	f.messages = append(f.messages, req)
	return &openim.SendCustomMessageResponse{}, f.failure
}

func TestDirectPushPolicyAndDelivery(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("isolated database required")
	}
	ctx := context.Background()
	db, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ids := []string{uuid.NewString(), uuid.NewString()}
	im := []string{"im" + strings.ReplaceAll(ids[0], "-", ""), "im" + strings.ReplaceAll(ids[1], "-", "")}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for i, id := range ids {
		exec("INSERT INTO users(id,username,password_hash,status,openim_user_id) VALUES($1,$2,'test','active',$3)", id, im[i], im[i])
	}
	defer func() {
		exec("DELETE FROM call_policies WHERE context_type='direct' AND context_id=ANY($1::text[])", []string{ids[0] + ":" + ids[1], ids[1] + ":" + ids[0]})
		exec("DELETE FROM video_calls WHERE created_by=$1", ids[0])
		exec("DELETE FROM users WHERE id=ANY($1::uuid[])", ids)
	}()
	repo := calls.NewRepository(db)
	prefs := notifications.NewRepository(db)
	mock := &directPushFixture{friend: im[0]}
	api := &API{users: auth.NewUserRepository(db), openIM: mock, videoCalls: repo, notificationPreferences: prefs}
	create := func(kind string) *calls.Call {
		t.Helper()
		room, err := repo.CreateWithMedia(ctx, ids[0], calls.Direct, ids[1], "", kind)
		if err != nil {
			t.Fatal(err)
		}
		return room
	}
	claim := func(room *calls.Call) calls.PushDelivery {
		t.Helper()
		items, err := repo.ClaimPushBatch(ctx, 50)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range items {
			if item.CallID == room.ID {
				return item
			}
		}
		t.Fatal("expected direct invite")
		return calls.PushDelivery{}
	}
	send := func(item calls.PushDelivery) {
		t.Helper()
		if err := api.sendCallPush(ctx, item); err != nil {
			t.Fatal(err)
		}
	}
	for _, kind := range []string{"voice", "video"} {
		room := create(kind)
		item := claim(room)
		tampered := item
		tampered.RecipientUserID = uuid.NewString()
		send(tampered)
		tampered = item
		tampered.Payload = map[string]any{"call_id": room.ID, "kind": "other"}
		send(tampered)
		for _, blocked := range im {
			mock.blocked = blocked
			send(item)
		}
		mock.blocked = ""
		mock.friend = ""
		send(item)
		mock.friend = im[0]
		disabled := false
		if _, err := prefs.PutGlobal(ctx, ids[1], notifications.Input{Enabled: &disabled}); err != nil {
			t.Fatal(err)
		}
		send(item)
		exec("DELETE FROM notification_global_preferences WHERE user_id=$1", ids[1])
		first, second := im[0], im[1]
		if first > second {
			first, second = second, first
		}
		conversationID := "si_" + first + "_" + second
		if _, err := prefs.PutConversation(ctx, ids[1], conversationID, notifications.Input{Enabled: &disabled}); err != nil {
			t.Fatal(err)
		}
		send(item)
		if err := prefs.DeleteConversation(ctx, ids[1], conversationID); err != nil {
			t.Fatal(err)
		}
		if len(mock.messages) != 0 {
			t.Fatal("restricted push escaped")
		}
		send(item)
		send(item)
		if len(mock.messages) != 1 || mock.messages[0].RecvID != im[1] ||
			!strings.EqualFold(mock.messages[0].OfflinePushInfo["title"].(string), kind+" call") ||
			strings.Contains(mock.messages[0].OfflinePushInfo["ex"].(string), room.RoomName) {
			t.Fatal("unexpected direct push")
		}
		mock.messages = nil
		if err := repo.FinishPush(ctx, item.ID, nil); err != nil {
			t.Fatal(err)
		}
		if err := repo.DeclineDirect(ctx, room.ID, ids[1]); err != nil {
			t.Fatal(err)
		}
	}
	room := create("voice")
	item := claim(room)
	exec("UPDATE video_calls SET created_at=now()-interval '61 seconds' WHERE id=$1", room.ID)
	send(item)
	exec("UPDATE video_calls SET status='ended',ended_at=now() WHERE id=$1", room.ID)
	room = create("video")
	item = claim(room)
	if err := repo.DeclineDirect(ctx, room.ID, ids[1]); err != nil {
		t.Fatal(err)
	}
	send(item)
	room = create("voice")
	item = claim(room)
	mock.failure = openim.ErrMessageNotSent
	if err := api.sendCallPush(ctx, item); err != openim.ErrMessageNotSent {
		t.Fatal("pre-dispatch failure must permit a retry")
	}
	if err := repo.FinishPush(ctx, item.ID, mock.failure); err != nil {
		t.Fatal(err)
	}
	exec("UPDATE video_call_push_outbox SET next_attempt_at=now() WHERE id=$1", item.ID)
	item = claim(room)
	mock.failure = context.DeadlineExceeded
	if err := api.sendCallPush(ctx, item); err != errDirectPushUnconfirmed {
		t.Fatal("ambiguous send must not be replayed")
	}
	mock.failure = nil
	send(item)
	if len(mock.messages) != 2 {
		t.Fatal("ambiguous response was replayed")
	}
	mock.messages = nil
	if err := repo.DeclineDirect(ctx, room.ID, ids[1]); err != nil {
		t.Fatal(err)
	}
	exec("INSERT INTO call_policies(context_type,context_id,call_notifications) VALUES('direct',$1,'deny_all')", room.ContextID)
	denied := create("voice")
	var count int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM video_call_push_outbox WHERE call_id=$1", denied.ID).Scan(&count); err != nil || count != 0 || len(mock.messages) != 0 {
		t.Fatal("stale or denied invite was sent")
	}
}
