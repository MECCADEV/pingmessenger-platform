CREATE TABLE nearby_visibility (
 user_id uuid PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
 session_id uuid NOT NULL REFERENCES device_sessions(id) ON DELETE CASCADE,
 renewal_hash bytea UNIQUE NOT NULL,
 cell_row integer NOT NULL CHECK (cell_row BETWEEN 0 AND 179999),
 cell_column integer NOT NULL CHECK (cell_column BETWEEN 0 AND 359999),
 precision_m integer NOT NULL CHECK (precision_m IN (100,1000,2000)),
 expires_at timestamptz NOT NULL
);
CREATE INDEX nearby_visibility_row ON nearby_visibility(cell_row,expires_at);
