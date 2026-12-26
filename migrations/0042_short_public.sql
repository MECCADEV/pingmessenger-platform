ALTER TABLE shorts DROP CONSTRAINT shorts_audience_check,
  ADD CONSTRAINT shorts_audience_check CHECK (audience IN ('private','friends','public'));
CREATE INDEX shorts_public_feed ON shorts(created_at DESC, id) WHERE audience = 'public';
CREATE TABLE short_likes (
  short_id uuid REFERENCES shorts(id) ON DELETE CASCADE,
  user_id uuid REFERENCES users(id) ON DELETE CASCADE,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY(short_id,user_id)
);
CREATE TABLE short_comments (
  id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  short_id uuid NOT NULL REFERENCES shorts(id) ON DELETE CASCADE,
  user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  request_id uuid NOT NULL,
  body text NOT NULL CHECK (char_length(body) BETWEEN 1 AND 300),
  created_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE(short_id,user_id,request_id)
);
CREATE INDEX short_comments_feed ON short_comments(short_id,created_at,id);
CREATE TABLE short_comment_reports (
  comment_id uuid REFERENCES short_comments(id) ON DELETE CASCADE,
  user_id uuid REFERENCES users(id) ON DELETE CASCADE,
  PRIMARY KEY(comment_id,user_id)
);
