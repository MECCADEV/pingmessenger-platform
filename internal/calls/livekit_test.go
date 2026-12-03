package calls

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestJoinTokenIsRoomScopedAndPublishesOnlyGrantedSources(t *testing.T) {
	media, err := NewLiveKit("http://livekit.example", "test-key", "test-secret", 5*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	token, err := media.JoinToken("room-123", "user-456", false, false)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("JWT parts=%d", len(parts))
	}
	claimsBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims struct {
		Identity string `json:"sub"`
		Video    struct {
			Room              string   `json:"room"`
			RoomJoin          bool     `json:"roomJoin"`
			RoomAdmin         bool     `json:"roomAdmin"`
			CanPublishSources []string `json:"canPublishSources"`
		} `json:"video"`
	}
	if err = json.Unmarshal(claimsBytes, &claims); err != nil {
		t.Fatal(err)
	}
	if claims.Identity != "user-456" || claims.Video.Room != "room-123" || !claims.Video.RoomJoin || claims.Video.RoomAdmin {
		t.Fatalf("unexpected token claims: %+v", claims)
	}
	if len(claims.Video.CanPublishSources) != 1 || claims.Video.CanPublishSources[0] != "microphone" {
		t.Fatalf("publish sources=%v, want microphone only", claims.Video.CanPublishSources)
	}
}

func TestNewLiveKitRequiresHTTPURL(t *testing.T) {
	if _, err := NewLiveKit("ws://livekit.example", "key", "secret", time.Minute); err == nil {
		t.Fatal("expected invalid API URL error")
	}
}
