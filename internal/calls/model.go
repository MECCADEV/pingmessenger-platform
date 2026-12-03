package calls

import "time"

const MaxCallParticipants = 100

type ContextType string

const (
	Direct    ContextType = "direct"
	Group     ContextType = "group"
	Community ContextType = "community"
)

type Call struct {
	ID               string      `json:"id"`
	ContextType      ContextType `json:"context_type"`
	ContextID        string      `json:"context_id"`
	RoomName         string      `json:"room_name"`
	Status           string      `json:"status"`
	CreatedBy        string      `json:"created_by"`
	ParticipantLimit int         `json:"participant_limit"`
	Version          int64       `json:"version"`
	CreatedAt        time.Time   `json:"created_at"`
	EndedAt          *time.Time  `json:"ended_at,omitempty"`
}

type Policy struct {
	ContextType             ContextType `json:"context_type"`
	ContextID               string      `json:"context_id"`
	MessageNotifications    string      `json:"message_notifications"`
	CallNotifications       string      `json:"call_notifications"`
	ScreenShareEnabled      bool        `json:"screen_share_enabled"`
	MaxParallelVideo        int         `json:"max_parallel_video"`
	MaxParallelScreenShare  int         `json:"max_parallel_screenshare"`
	AllowParticipantRemoval bool        `json:"allow_participant_removal"`
	Version                 int64       `json:"version"`
	UpdatedAt               time.Time   `json:"updated_at"`
}

type Event struct {
	ID        int64          `json:"id"`
	CallID    string         `json:"call_id"`
	Version   int64          `json:"version"`
	Type      string         `json:"type"`
	Payload   map[string]any `json:"payload"`
	CreatedAt time.Time      `json:"created_at"`
}

type Participant struct {
	CallID          string     `json:"call_id"`
	UserID          string     `json:"user_id"`
	State           string     `json:"state"`
	CanPublishVideo bool       `json:"can_publish_video"`
	CanShareScreen  bool       `json:"can_share_screen"`
	JoinedAt        *time.Time `json:"joined_at,omitempty"`
}

type PermissionRequest struct {
	ID         string     `json:"id"`
	CallID     string     `json:"call_id"`
	UserID     string     `json:"user_id"`
	Capability string     `json:"capability"`
	Status     string     `json:"status"`
	ReviewedBy string     `json:"reviewed_by,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
	ReviewedAt *time.Time `json:"reviewed_at,omitempty"`
}

type PolicyInput struct {
	MessageNotifications    *string `json:"message_notifications"`
	CallNotifications       *string `json:"call_notifications"`
	ScreenShareEnabled      *bool   `json:"screen_share_enabled"`
	MaxParallelVideo        *int    `json:"max_parallel_video"`
	MaxParallelScreenShare  *int    `json:"max_parallel_screenshare"`
	AllowParticipantRemoval *bool   `json:"allow_participant_removal"`
}

type MemberRole struct {
	Role                  string `json:"role"`
	CanStartCalls         bool   `json:"can_start_calls"`
	CanRemoveParticipants bool   `json:"can_remove_participants"`
}
