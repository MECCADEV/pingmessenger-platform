CREATE TABLE web_login_requests (
  id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
  browser_hash BYTEA NOT NULL CHECK (octet_length(browser_hash) = 32),
  scan_hash BYTEA NOT NULL CHECK (octet_length(scan_hash) = 32),
  state TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending','approved','denied','cancelled','consumed')),
  approver_session UUID REFERENCES device_sessions(id) ON DELETE CASCADE,
  expires_at TIMESTAMPTZ NOT NULL DEFAULT (clock_timestamp() + interval '90 seconds'),
  CHECK ((state IN ('approved','consumed')) = (approver_session IS NOT NULL))
);
CREATE INDEX web_login_requests_expiry ON web_login_requests(expires_at);

-- The app handler supplies its authenticated session ID after an explicit decision.
CREATE FUNCTION decide_web_login(request_id UUID, scanned_hash BYTEA, session_id UUID, approve BOOLEAN)
RETURNS BOOLEAN LANGUAGE sql AS $$
  WITH changed AS (
    UPDATE web_login_requests r
       SET state = CASE WHEN approve THEN 'approved' ELSE 'denied' END,
           approver_session = CASE WHEN approve THEN s.id END
      FROM device_sessions s JOIN users u ON u.id = s.user_id
     WHERE r.id = request_id AND r.scan_hash = scanned_hash AND r.state = 'pending'
       AND r.expires_at > clock_timestamp() AND s.id = session_id
       AND s.platform_id IN ('android','ios') AND s.revoked_at IS NULL AND s.expires_at > clock_timestamp()
       AND u.status = 'active' AND u.deleted_at IS NULL
    RETURNING r.id
  ) SELECT EXISTS (SELECT 1 FROM changed)
$$;

-- Call inside the same transaction that inserts the new PC device session.
CREATE FUNCTION consume_web_login(request_id UUID, presented_browser_hash BYTEA)
RETURNS UUID LANGUAGE sql AS $$
  UPDATE web_login_requests r SET state = 'consumed'
    FROM device_sessions s JOIN users u ON u.id = s.user_id
   WHERE r.id = request_id AND r.browser_hash = presented_browser_hash
     AND r.state = 'approved' AND r.expires_at > clock_timestamp()
     AND s.id = r.approver_session AND s.platform_id IN ('android','ios') AND s.revoked_at IS NULL AND s.expires_at > clock_timestamp()
     AND u.status = 'active' AND u.deleted_at IS NULL
  RETURNING s.user_id
$$;
CREATE FUNCTION cancel_web_login(request_id UUID, presented_browser_hash BYTEA)
RETURNS BOOLEAN LANGUAGE sql AS $$
  WITH changed AS (
    UPDATE web_login_requests SET state = 'cancelled', approver_session = NULL
     WHERE id = request_id AND browser_hash = presented_browser_hash
       AND state IN ('pending','approved') AND expires_at > clock_timestamp()
    RETURNING id
  ) SELECT EXISTS (SELECT 1 FROM changed)
$$;

CREATE FUNCTION exchange_web_login(request_id UUID, browser_proof BYTEA, refresh_hash TEXT, session_expiry TIMESTAMPTZ)
RETURNS TABLE(session_id UUID, account_id UUID) LANGUAGE sql AS $$
  INSERT INTO device_sessions(user_id,refresh_token_hash,platform_id,device_name,expires_at)
  SELECT uid,refresh_hash,'web','PingChat Web',session_expiry
  FROM consume_web_login(request_id,browser_proof) AS approved(uid)
  WHERE uid IS NOT NULL
  RETURNING id,user_id
$$;
