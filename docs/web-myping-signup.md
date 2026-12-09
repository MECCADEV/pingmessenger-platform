# PingChat web MyPing signup

The same Platform signup issues the 12-digit MyPing used by iOS and Android.
This feature is disabled by default. It only adds signup and the new browser's
session read/logout; it does not enable QR pairing or a web password login route.
Native account handling, terms enforcement configuration, and mobile API routes
are unchanged. The response contains the assigned MyPing and a host-only web
session cookie, not a mobile access or refresh token.

A new table tracks opaque hashed web session cookies. The existing users and
device tables remain authoritative. The shared Redis limiter must be available
before the route is registered. Separate stage and production secrets and
origins must be used; preview cannot point to production. Configure
PINGCHAT_WEB_SIGNUP_ORIGIN and a unique random 43-character base64url
PINGCHAT_WEB_SIGNUP_GATEWAY_TOKEN in the Platform deployment secret, and the
matching secret on the intended Cloudflare Pages environment. Do not place the
token in Git, browser JavaScript, or the dashboard's plain-text variables.

On Pages set PINGCHAT_WEB_ALLOWED_ORIGIN, PINGCHAT_PLATFORM_ORIGIN, and
PINGCHAT_WEB_GATEWAY_ENABLED=true for the intended environment only. Keep the
gateway off pending a successful isolated health, signup, native sign-in,
dedupe, and logout check. The Pages code forwards only explicit signup/session
routes; all other static Pages routes use their existing path.

Roll back by disabling the gateway and removing the signup origin feature
setting, then verify the previous mobile health and routes. Do not delete
user records or drop the new session table to roll back. Observe latency and
attempt rates, and plan bounded expiry housekeeping for this feature's own
expired cookie/session records before public activation.
