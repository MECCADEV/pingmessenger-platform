package httpapi

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"pingmessenger/internal/auth"
	"pingmessenger/internal/calls"
	"pingmessenger/internal/openim"
)

// Verify an invitation retry cannot block an ordinary OpenIM message send.
// The fake fails the first call-invite projection, while the ordinary message
// succeeds and a retry later delivers the invitation successfully.
func TestCallInviteRetryRunsAlongsideOpenIMMessageDelivery(t *testing.T) {
	databaseURL := os.Getenv("TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("TEST_DATABASE_URL is not configured")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	ids := []string{uuid.NewString(), uuid.NewString()}
	openIDs := []string{"im" + strings.ReplaceAll(ids[0], "-", ""), "im" + strings.ReplaceAll(ids[1], "-", "")}
	for i, id := range ids {
		username := fmt.Sprintf("call-delivery-%d-%s", i, strings.ReplaceAll(id, "-", ""))
		if _, err = pool.Exec(ctx, `INSERT INTO users(id,username,password_hash,status,openim_user_id) VALUES($1,$2,'test','active',$3)`, id, username, openIDs[i]); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id=ANY($1::uuid[])`, ids) })
	repo := calls.NewRepository(pool)
	community, err := repo.CreateCommunity(ctx, ids[0], "call delivery retry")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup := context.Background()
		_, _ = pool.Exec(cleanup, `DELETE FROM video_calls WHERE context_type='community' AND context_id=$1`, community)
		_, _ = pool.Exec(cleanup, `DELETE FROM communities WHERE id=$1`, community)
	})
	if err = repo.PutCommunityMember(ctx, community, ids[0], ids[1], calls.MemberRole{Role: "member"}); err != nil {
		t.Fatal(err)
	}
	allow := "allow_all"
	if _, err = repo.PutPolicy(ctx, ids[0], calls.Community, community, calls.PolicyInput{CallNotifications: &allow}); err != nil {
		t.Fatal(err)
	}
	call, err := repo.Create(ctx, ids[0], calls.Community, community, "")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Exec(context.Background(), `DELETE FROM video_calls WHERE id=$1`, call.ID)

	fake := &callDeliveryOpenIM{targetRecipient: openIDs[1], inviteDelivered: make(chan struct{}, 1)}
	api := &API{users: auth.NewUserRepository(pool), openIM: fake, videoCalls: repo}
	invite := calls.PushDelivery{CallID: call.ID, CreatorID: ids[0], ContextType: calls.Community, ContextID: community, RecipientUserID: ids[1], Payload: map[string]any{"call_id": call.ID}}
	inviteErr := make(chan error, 1)
	go func() { inviteErr <- api.sendCallPush(ctx, invite) }()
	messageDone := make(chan error, 1)
	go func() {
		_, sendErr := fake.SendCustomMessage(ctx, &openim.SendCustomMessageRequest{SendID: openIDs[0], RecvID: openIDs[1], ContentType: 1, SessionType: 1, Content: map[string]any{"text": "concurrent message"}, Ex: `{"kind":"ordinary_message"}`})
		messageDone <- sendErr
	}()
	select {
	case err = <-messageDone:
		if err != nil {
			t.Fatalf("ordinary message failed while invite retries: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ordinary OpenIM message blocked behind call invitation delivery")
	}
	select {
	case err = <-inviteErr:
		if err == nil {
			t.Fatal("expected simulated first call-invite delivery failure")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("call invite delivery did not finish")
	}
	if err = api.sendCallPush(ctx, invite); err != nil {
		t.Fatalf("call invite retry failed: %v", err)
	}
	select {
	case <-fake.inviteDelivered:
	case <-time.After(8 * time.Second):
		t.Fatalf("call invitation retry was not accepted; attempts=%d", fake.inviteAttempts.Load())
	}
	if got := fake.inviteAttempts.Load(); got < 2 {
		t.Fatalf("invite attempts=%d, expected initial failure plus retry", got)
	}
	if _, err = repo.Get(ctx, call.ID); err != nil {
		t.Fatalf("call state disappeared during delivery retry: %v", err)
	}
}

type callDeliveryOpenIM struct {
	openim.Client
	targetRecipient string
	failedOnce      atomic.Bool
	inviteAttempts  atomic.Int32
	inviteDelivered chan struct{}
}

func (m *callDeliveryOpenIM) SendCustomMessage(_ context.Context, req *openim.SendCustomMessageRequest) (*openim.SendCustomMessageResponse, error) {
	if req.RecvID == m.targetRecipient && strings.Contains(req.Ex, "call_invite") {
		m.inviteAttempts.Add(1)
		if m.failedOnce.CompareAndSwap(false, true) {
			return nil, fmt.Errorf("simulated first-attempt push outage")
		}
		select {
		case m.inviteDelivered <- struct{}{}:
		default:
		}
	}
	return &openim.SendCustomMessageResponse{ServerMsgID: uuid.NewString()}, nil
}
