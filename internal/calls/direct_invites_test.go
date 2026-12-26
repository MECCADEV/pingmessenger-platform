package calls

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestDirectInvitationLifecycle(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("local database not configured")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	repo := NewRepository(pool)
	owner, peer, unrelated := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, id := range []string{owner, peer, unrelated} {
		if _, err := pool.Exec(ctx, "INSERT INTO users(id, username, password_hash, status) VALUES($1,$2,'fixture','active')", id, id); err != nil {
			t.Fatal(err)
		}
	}
	call, err := repo.CreateWithMedia(ctx, owner, Direct, peer, "", "voice")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{owner, unrelated} {
		items, err := repo.PendingDirect(ctx, id)
		if err != nil || len(items) != 0 {
			t.Fatalf("unexpected invitation for another account: %v", err)
		}
		if !errors.Is(repo.DeclineDirect(ctx, call.ID, id), ErrPermission) {
			t.Fatal("non-recipient could decline")
		}
	}
	items, err := repo.PendingDirect(ctx, peer)
	if err != nil || len(items) != 1 || items[0].ID != call.ID || items[0].Kind != "voice" {
		t.Fatalf("incoming: %v %v", items, err)
	}
	if err := repo.DeclineDirect(ctx, call.ID, peer); err != nil {
		t.Fatal(err)
	}
	if state, err := repo.Get(ctx, call.ID); err != nil || state.Status != "ended" {
		t.Fatal("decline did not end room")
	}
	if _, err := repo.Join(ctx, call.ID, peer, true, 2, 0, false); !errors.Is(err, ErrNotFound) {
		t.Fatal("joined declined call")
	}
	video, err := repo.CreateWithMedia(ctx, owner, Direct, peer, "", "video")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.Join(ctx, video.ID, peer, true, 2, 0, false); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(repo.DeclineDirect(ctx, video.ID, peer), ErrConflict) {
		t.Fatal("declined already joined room")
	}
	if _, err := repo.Join(ctx, video.ID, owner, true, 2, 0, false); err != nil {
		t.Fatal(err)
	}
	if err := repo.Leave(ctx, video.ID, peer, false); err != nil {
		t.Fatal(err)
	}
	if err := repo.End(ctx, video.ID, owner); err != nil {
		t.Fatal(err)
	}
	for _, reason := range []string{"cancelled", "expired"} {
		room, err := repo.CreateWithMedia(ctx, owner, Direct, peer, "", "voice")
		if err != nil {
			t.Fatal(err)
		}
		if reason == "cancelled" {
			if err := repo.End(ctx, room.ID, owner); err != nil {
				t.Fatal(err)
			}
		} else if _, err := pool.Exec(ctx, "UPDATE video_calls SET created_at=now()-interval '61 seconds' WHERE id=$1", room.ID); err != nil {
			t.Fatal(err)
		}
		items, err := repo.PendingDirect(ctx, peer)
		if err != nil || len(items) != 0 {
			t.Fatalf("%s call appeared on reconnect: %v %v", reason, items, err)
		}
		if _, err := repo.Join(ctx, room.ID, peer, true, 2, 0, false); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%s call admitted a late recipient: %v", reason, err)
		}
	}
}
