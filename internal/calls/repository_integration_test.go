package calls

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestConcurrentJoinsEnforce100ParticipantsAndAreIdempotent(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL is not configured")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	userIDs := make([]string, MaxCallParticipants+1)
	for i := range userIDs {
		userIDs[i] = uuid.NewString()
		username := fmt.Sprintf("call-cap-%d-%s", i, strings.ReplaceAll(userIDs[i], "-", ""))
		if _, err = pool.Exec(ctx, `INSERT INTO users(id,username,password_hash,status) VALUES($1,$2,'test','active')`, userIDs[i], username); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id=ANY($1::uuid[])`, userIDs) })
	repo := NewRepository(pool)
	call, err := repo.Create(ctx, userIDs[0], Group, "cap-"+uuid.NewString(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM video_calls WHERE id=$1`, call.ID) })
	var wg sync.WaitGroup
	var joined, capacity atomic.Int32
	errs := make(chan error, len(userIDs))
	for _, userID := range userIDs {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			_, joinErr := repo.Join(ctx, call.ID, id, true, MaxCallParticipants, 0, false)
			if joinErr == nil {
				joined.Add(1)
			} else if joinErr == ErrCapacity {
				capacity.Add(1)
			} else {
				errs <- joinErr
			}
		}(userID)
	}
	wg.Wait()
	close(errs)
	for joinErr := range errs {
		t.Errorf("unexpected join error: %v", joinErr)
	}
	if got := joined.Load(); got != MaxCallParticipants {
		t.Fatalf("joined=%d, want %d", got, MaxCallParticipants)
	}
	if got := capacity.Load(); got != 1 {
		t.Fatalf("capacity rejections=%d, want 1", got)
	}
	if _, err = repo.Join(ctx, call.ID, userIDs[0], true, MaxCallParticipants, 0, false); err != nil {
		t.Fatalf("idempotent repeat join: %v", err)
	}
	count, err := repo.CountActive(ctx, call.ID)
	if err != nil || count != MaxCallParticipants {
		t.Fatalf("active count=%d err=%v", count, err)
	}
	var events int
	if err = pool.QueryRow(ctx, `SELECT count(*) FROM video_call_events WHERE call_id=$1 AND event_type='participant.joined'`, call.ID).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != MaxCallParticipants {
		t.Fatalf("participant.joined events=%d, want one per participant", events)
	}
}

func TestLiveKitWebhookReplayAndOutOfOrderEventsDoNotRegressParticipant(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL is not configured")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	userID := uuid.NewString()
	username := "call-hook-" + strings.ReplaceAll(userID, "-", "")
	if _, err = pool.Exec(ctx, `INSERT INTO users(id,username,password_hash,status) VALUES($1,$2,'test','active')`, userID, username); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, userID) })
	repo := NewRepository(pool)
	call, err := repo.Create(ctx, userID, Group, "hook-"+uuid.NewString(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM video_calls WHERE id=$1`, call.ID) })
	if _, err = repo.Join(ctx, call.ID, userID, true, MaxCallParticipants, 0, false); err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Truncate(time.Second)
	eventNewer, eventOlder := uuid.NewString(), uuid.NewString()
	if err = repo.ApplyLiveKitEvent(ctx, eventNewer, call.ID, "participant_left", userID, base.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err = repo.ApplyLiveKitEvent(ctx, eventOlder, call.ID, "participant_joined", userID, base.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err = repo.ApplyLiveKitEvent(ctx, eventNewer, call.ID, "participant_joined", userID, base.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	p, err := repo.Participant(ctx, call.ID, userID)
	if err != nil {
		t.Fatal(err)
	}
	if p.State != "left" {
		t.Fatalf("participant state=%q after replay/out-of-order event, want left", p.State)
	}
	if err = repo.ApplyLiveKitEvent(ctx, uuid.NewString(), call.ID, "room_finished", "", base.Add(4*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err = repo.ApplyLiveKitEvent(ctx, uuid.NewString(), call.ID, "participant_joined", userID, base.Add(5*time.Second)); err != nil {
		t.Fatal(err)
	}
	p, err = repo.Participant(ctx, call.ID, userID)
	if err != nil || p.State != "left" {
		t.Fatalf("late webhook changed ended-call participant state=%v err=%v", p, err)
	}
	ended, err := repo.Get(ctx, call.ID)
	if err != nil || ended.Status != "ended" {
		t.Fatalf("room-finished state=%v err=%v", ended, err)
	}
	var eventCount int
	if err = pool.QueryRow(ctx, `SELECT count(*) FROM video_call_events WHERE call_id=$1 AND event_type IN ('participant.joined','participant.left')`, call.ID).Scan(&eventCount); err != nil {
		t.Fatal(err)
	}
	if eventCount != 2 {
		t.Fatalf("participant event count=%d want 2", eventCount)
	}
}

func TestCallInviteOutboxIsPolicyGatedAndRetriesWithoutRollingBackCall(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL is not configured")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	ids := []string{uuid.NewString(), uuid.NewString()}
	for i, id := range ids {
		username := fmt.Sprintf("call-push-%d-%s", i, strings.ReplaceAll(id, "-", ""))
		if _, err = pool.Exec(ctx, `INSERT INTO users(id,username,password_hash,status) VALUES($1,$2,'test','active')`, id, username); err != nil {
			t.Fatal(err)
		}
	}
	repo := NewRepository(pool)
	community, err := repo.CreateCommunity(ctx, ids[0], "push retry test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup := context.Background()
		_, _ = pool.Exec(cleanup, `DELETE FROM video_calls WHERE context_type='community' AND context_id=$1`, community)
		_, _ = pool.Exec(cleanup, `DELETE FROM communities WHERE id=$1`, community)
		_, _ = pool.Exec(cleanup, `DELETE FROM users WHERE id=ANY($1::uuid[])`, ids)
	})
	if err = repo.PutCommunityMember(ctx, community, ids[0], ids[1], MemberRole{Role: "member"}); err != nil {
		t.Fatal(err)
	}
	first, err := repo.Create(ctx, ids[0], Community, community, "")
	if err != nil {
		t.Fatal(err)
	}
	var count int
	if err = pool.QueryRow(ctx, `SELECT count(*) FROM video_call_push_outbox WHERE call_id=$1`, first.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("default-deny outbox rows=%d err=%v", count, err)
	}
	if err = repo.End(ctx, first.ID, ids[0]); err != nil {
		t.Fatal(err)
	}
	allow := "allow_all"
	if _, err = repo.PutPolicy(ctx, ids[0], Community, community, PolicyInput{CallNotifications: &allow}); err != nil {
		t.Fatal(err)
	}
	call, err := repo.Create(ctx, ids[0], Community, community, "")
	if err != nil {
		t.Fatal(err)
	}
	var deliveryID int64
	if err = pool.QueryRow(ctx, `SELECT id FROM video_call_push_outbox WHERE call_id=$1 AND user_id=$2`, call.ID, ids[1]).Scan(&deliveryID); err != nil {
		t.Fatal(err)
	}
	if err = repo.FinishPush(ctx, deliveryID, fmt.Errorf("simulated OpenIM delivery outage")); err != nil {
		t.Fatal(err)
	}
	if _, err = repo.Get(ctx, call.ID); err != nil {
		t.Fatalf("push failure changed committed call state: %v", err)
	}
	var retryAt time.Time
	if err = pool.QueryRow(ctx, `SELECT next_attempt_at FROM video_call_push_outbox WHERE id=$1`, deliveryID).Scan(&retryAt); err != nil {
		t.Fatal(err)
	}
	if !retryAt.After(time.Now()) {
		t.Fatalf("failed invitation was not scheduled for retry: %s", retryAt)
	}
	var eventCount int
	if err = pool.QueryRow(ctx, `SELECT count(*) FROM video_call_events WHERE call_id=$1`, call.ID).Scan(&eventCount); err != nil || eventCount == 0 {
		t.Fatalf("call events unavailable during push failure: count=%d err=%v", eventCount, err)
	}
}

func TestDirectGroupAndCommunityCallsAreDiscoverable(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL is not configured")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	ids := []string{uuid.NewString(), uuid.NewString()}
	for i, id := range ids {
		username := fmt.Sprintf("call-types-%d-%s", i, strings.ReplaceAll(id, "-", ""))
		if _, err = pool.Exec(ctx, `INSERT INTO users(id,username,password_hash,status) VALUES($1,$2,'test','active')`, id, username); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DELETE FROM users WHERE id=ANY($1::uuid[])`, ids) })
	repo := NewRepository(pool)
	community, err := repo.CreateCommunity(ctx, ids[0], "call type discovery")
	if err != nil {
		t.Fatal(err)
	}
	contexts := []struct {
		typ ContextType
		id  string
	}{
		{Direct, ids[1]}, {Group, "group-" + uuid.NewString()}, {Community, community},
	}
	created := make([]string, 0, len(contexts))
	for _, item := range contexts {
		call, createErr := repo.Create(ctx, ids[0], item.typ, item.id, "")
		if createErr != nil {
			t.Fatalf("create %s call: %v", item.typ, createErr)
		}
		created = append(created, call.ID)
		if item.typ == Direct {
			want := ids[0] + ":" + ids[1]
			if ids[0] > ids[1] {
				want = ids[1] + ":" + ids[0]
			}
			if call.ContextID != want {
				t.Fatalf("canonical direct context=%q want=%q", call.ContextID, want)
			}
		}
		list, listErr := repo.List(ctx, item.typ, call.ContextID, 10)
		if listErr != nil || len(list) != 1 || list[0].ID != call.ID {
			t.Fatalf("list %s calls=%#v err=%v", item.typ, list, listErr)
		}
	}
	t.Cleanup(func() {
		for _, id := range created {
			_, _ = pool.Exec(context.Background(), `DELETE FROM video_calls WHERE id=$1`, id)
		}
		_, _ = pool.Exec(context.Background(), `DELETE FROM communities WHERE id=$1`, community)
	})
}
