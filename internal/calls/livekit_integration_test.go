package calls

import (
	"context"
	"os"
	"testing"

	livekit "github.com/livekit/protocol/livekit"
	lksdk "github.com/livekit/server-sdk-go/v2"
)

func TestLiveKitRoomServiceCredentialsAndReachability(t *testing.T) {
	serverURL, key, secret := os.Getenv("LIVEKIT_TEST_URL"), os.Getenv("LIVEKIT_TEST_API_KEY"), os.Getenv("LIVEKIT_TEST_API_SECRET")
	if serverURL == "" || key == "" || secret == "" {
		t.Skip("LIVEKIT_TEST_URL, LIVEKIT_TEST_API_KEY, and LIVEKIT_TEST_API_SECRET are not configured")
	}
	client := lksdk.NewRoomServiceClient(serverURL, key, secret)
	if _, err := client.ListRooms(context.Background(), &livekit.ListRoomsRequest{}); err != nil {
		t.Fatalf("LiveKit RoomService ListRooms: %v", err)
	}
}
