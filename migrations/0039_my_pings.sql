CREATE TABLE my_pings (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 user_id uuid NOT NULL REFERENCES users(id) ON DELETE CASCADE,
 title text NOT NULL CHECK (char_length(title) BETWEEN 1 AND 40),
 description text NOT NULL CHECK (char_length(description) BETWEEN 1 AND 200),
 created_at timestamptz NOT NULL DEFAULT now(),
 expires_at timestamptz NOT NULL
);
CREATE INDEX my_pings_owner_expiry ON my_pings(user_id,expires_at);
