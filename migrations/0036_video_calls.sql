CREATE TYPE call_context_type AS ENUM ('direct', 'group', 'community');
CREATE TYPE call_status AS ENUM ('active', 'ended');
CREATE TYPE call_notification_mode AS ENUM ('allow_all', 'deny_all');
CREATE TYPE message_notification_mode AS ENUM ('mute_all', 'none', 'mentions');

CREATE TABLE communities (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  name TEXT NOT NULL CHECK (length(trim(name)) BETWEEN 1 AND 120),
  created_by UUID NOT NULL REFERENCES users(id),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE community_members (
  community_id UUID NOT NULL REFERENCES communities(id) ON DELETE CASCADE,
  user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  role TEXT NOT NULL CHECK (role IN ('owner', 'admin', 'moderator', 'member')),
  can_start_calls BOOLEAN NOT NULL DEFAULT false,
  can_remove_participants BOOLEAN NOT NULL DEFAULT false,
  joined_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (community_id, user_id)
);

CREATE TABLE call_policies (
  context_type call_context_type NOT NULL,
  context_id TEXT NOT NULL,
  message_notifications message_notification_mode NOT NULL DEFAULT 'none',
  call_notifications call_notification_mode NOT NULL DEFAULT 'deny_all',
  screen_share_enabled BOOLEAN NOT NULL DEFAULT false,
  max_parallel_video INTEGER NOT NULL DEFAULT 4 CHECK (max_parallel_video BETWEEN 0 AND 100),
  max_parallel_screenshare INTEGER NOT NULL DEFAULT 1 CHECK (max_parallel_screenshare BETWEEN 0 AND 100),
  allow_participant_removal BOOLEAN NOT NULL DEFAULT false,
  updated_by UUID REFERENCES users(id),
  version BIGINT NOT NULL DEFAULT 1,
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (context_type, context_id)
);

CREATE TABLE video_calls (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  context_type call_context_type NOT NULL,
  context_id TEXT NOT NULL,
  room_name TEXT NOT NULL UNIQUE,
  status call_status NOT NULL DEFAULT 'active',
  created_by UUID NOT NULL REFERENCES users(id),
  password_hash TEXT,
  participant_limit INTEGER NOT NULL DEFAULT 100 CHECK (participant_limit BETWEEN 2 AND 100),
  version BIGINT NOT NULL DEFAULT 1,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  ended_at TIMESTAMPTZ
);
CREATE UNIQUE INDEX video_calls_one_active_context ON video_calls(context_type, context_id) WHERE status='active';
CREATE INDEX video_calls_context_created ON video_calls(context_type, context_id, created_at DESC);

CREATE TABLE video_call_participants (
  call_id UUID NOT NULL REFERENCES video_calls(id) ON DELETE CASCADE,
  user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  state TEXT NOT NULL CHECK (state IN ('joined', 'left', 'removed')),
  can_publish_video BOOLEAN NOT NULL DEFAULT false,
  can_share_screen BOOLEAN NOT NULL DEFAULT false,
  joined_at TIMESTAMPTZ,
  webhook_updated_at TIMESTAMPTZ,
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (call_id, user_id)
);
CREATE INDEX video_call_participants_live ON video_call_participants(call_id) WHERE state='joined';

CREATE TABLE video_call_permission_requests (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  call_id UUID NOT NULL REFERENCES video_calls(id) ON DELETE CASCADE,
  user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  capability TEXT NOT NULL CHECK (capability IN ('video', 'screen_share')),
  status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'denied')),
  reviewed_by UUID REFERENCES users(id),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  reviewed_at TIMESTAMPTZ,
  UNIQUE (call_id, user_id, capability, status)
);

CREATE TABLE video_call_events (
  id BIGSERIAL PRIMARY KEY,
  call_id UUID NOT NULL REFERENCES video_calls(id) ON DELETE CASCADE,
  call_version BIGINT NOT NULL,
  event_type TEXT NOT NULL,
  payload JSONB NOT NULL DEFAULT '{}',
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (call_id, call_version)
);
CREATE INDEX video_call_events_replay ON video_call_events(call_id, call_version);

CREATE TABLE video_call_webhook_events (
  event_id TEXT PRIMARY KEY,
  call_id UUID NOT NULL REFERENCES video_calls(id) ON DELETE CASCADE,
  event_type TEXT NOT NULL,
  created_at TIMESTAMPTZ NOT NULL
);

CREATE TABLE video_call_push_outbox (
  id BIGSERIAL PRIMARY KEY,
  call_id UUID NOT NULL REFERENCES video_calls(id) ON DELETE CASCADE,
  user_id UUID REFERENCES users(id) ON DELETE CASCADE,
  recipient_group_id TEXT,
  event_type TEXT NOT NULL,
  payload JSONB NOT NULL,
  attempts INTEGER NOT NULL DEFAULT 0,
  locked_until TIMESTAMPTZ,
  next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  delivered_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CHECK ((user_id IS NULL) <> (recipient_group_id IS NULL))
);
CREATE UNIQUE INDEX video_call_push_user_once ON video_call_push_outbox(call_id,user_id,event_type) WHERE user_id IS NOT NULL;
CREATE UNIQUE INDEX video_call_push_group_once ON video_call_push_outbox(call_id,recipient_group_id,event_type) WHERE recipient_group_id IS NOT NULL;

CREATE OR REPLACE FUNCTION notify_video_call_event() RETURNS trigger AS $$
BEGIN
  PERFORM pg_notify('video_call_events', NEW.call_id::text || ':' || NEW.call_version::text);
  RETURN NEW;
END;
$$ LANGUAGE plpgsql;
CREATE TRIGGER video_call_event_notify AFTER INSERT ON video_call_events
  FOR EACH ROW EXECUTE FUNCTION notify_video_call_event();
