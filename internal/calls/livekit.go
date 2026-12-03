package calls

import (
	"context"
	"fmt"
	"net/url"
	"time"

	"github.com/livekit/protocol/auth"
	livekit "github.com/livekit/protocol/livekit"
	lksdk "github.com/livekit/server-sdk-go/v2"
)

type Media interface {
	JoinToken(room, identity string, canPublishVideo, canShareScreen bool) (string, error)
	RemoveParticipant(context.Context, string, string) error
	SetParticipantPermissions(context.Context, string, string, bool, bool) error
	DeleteRoom(context.Context, string) error
}

type LiveKit struct {
	key, secret string
	room        *lksdk.RoomServiceClient
	ttl         time.Duration
}

func NewLiveKit(serverURL, key, secret string, ttl time.Duration) (*LiveKit, error) {
	parsed, err := url.Parse(serverURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, fmt.Errorf("LiveKit API URL must be an absolute HTTP(S) URL")
	}
	if ttl <= 0 || ttl > time.Hour {
		ttl = 10 * time.Minute
	}
	return &LiveKit{key: key, secret: secret, room: lksdk.NewRoomServiceClient(serverURL, key, secret), ttl: ttl}, nil
}

func (l *LiveKit) JoinToken(room, identity string, canPublishVideo, canShareScreen bool) (string, error) {
	grant := &auth.VideoGrant{RoomJoin: true, Room: room}
	grant.SetCanSubscribe(true)
	grant.SetCanPublish(true)
	grant.SetCanPublishSources([]livekit.TrackSource{livekit.TrackSource_MICROPHONE})
	sources := []livekit.TrackSource{livekit.TrackSource_MICROPHONE}
	if canPublishVideo {
		sources = append(sources, livekit.TrackSource_CAMERA)
	}
	if canShareScreen {
		sources = append(sources, livekit.TrackSource_SCREEN_SHARE, livekit.TrackSource_SCREEN_SHARE_AUDIO)
	}
	grant.SetCanPublishSources(sources)
	return auth.NewAccessToken(l.key, l.secret).SetIdentity(identity).SetValidFor(l.ttl).SetVideoGrant(grant).ToJWT()
}

func (l *LiveKit) RemoveParticipant(ctx context.Context, room, identity string) error {
	_, err := l.room.RemoveParticipant(ctx, &livekit.RoomParticipantIdentity{Room: room, Identity: identity})
	return err
}

func (l *LiveKit) SetParticipantPermissions(ctx context.Context, room, identity string, canPublishVideo, canShareScreen bool) error {
	sources := []livekit.TrackSource{livekit.TrackSource_MICROPHONE}
	if canPublishVideo {
		sources = append(sources, livekit.TrackSource_CAMERA)
	}
	if canShareScreen {
		sources = append(sources, livekit.TrackSource_SCREEN_SHARE, livekit.TrackSource_SCREEN_SHARE_AUDIO)
	}
	_, err := l.room.UpdateParticipant(ctx, &livekit.UpdateParticipantRequest{
		Room: room, Identity: identity,
		Permission: &livekit.ParticipantPermission{CanSubscribe: true, CanPublish: true, CanPublishData: false, CanPublishSources: sources},
	})
	return err
}

func (l *LiveKit) DeleteRoom(ctx context.Context, room string) error {
	_, err := l.room.DeleteRoom(ctx, &livekit.DeleteRoomRequest{Room: room})
	return err
}
