CREATE TABLE pingchat_web_signup_cookie (
    digest text PRIMARY KEY CHECK (length(digest) = 64),
    device_session uuid NOT NULL UNIQUE REFERENCES device_sessions(id) ON DELETE CASCADE,
    expires_at timestamptz NOT NULL
);
CREATE INDEX pingchat_web_signup_cookie_expiry ON pingchat_web_signup_cookie (expires_at);
