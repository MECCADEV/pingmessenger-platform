CREATE TABLE shorts (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  owner_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  request_id UUID NOT NULL,
  request_hash TEXT NOT NULL,
  caption TEXT NOT NULL CHECK (length(caption) <= 240),
  audience TEXT NOT NULL CHECK (audience IN ('private', 'friends')),
  media BYTEA NOT NULL CHECK (octet_length(media) BETWEEN 12 AND 8388608),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (owner_id, request_id)
);
CREATE INDEX shorts_owner_feed ON shorts(owner_id, created_at DESC, id);
