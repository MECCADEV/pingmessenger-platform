import {PGlite} from '@electric-sql/pglite'
import {PGLiteSocketServer} from '@electric-sql/pglite-socket'
import {readFileSync} from 'node:fs'
import {spawn} from 'node:child_process'
import {createHash,randomBytes} from 'node:crypto'
const db=await PGlite.create()
await db.exec(`create table users(id uuid primary key,username text,nickname text,status text,deleted_at timestamptz);
create table device_sessions(id uuid primary key default gen_random_uuid(),user_id uuid references users,revoked_at timestamptz,expires_at timestamptz,platform_id text,refresh_token_hash text unique,device_name text);
insert into users values(gen_random_uuid(),'fixture','fixture','active',null);
insert into device_sessions(user_id,expires_at,platform_id) select id,now()+interval '1 hour','android' from users;`)
await db.exec(readFileSync('migrations/0037_pingchat_web_myping.sql','utf8'))
const legacyCookie=randomBytes(32).toString('base64url')
const digest=createHash('sha256').update(legacyCookie).digest('hex')
await db.query(`WITH legacy AS (
  INSERT INTO device_sessions(user_id,expires_at,platform_id)
    SELECT id,now()+interval '1 hour','web-signup' FROM users RETURNING id,expires_at
)
INSERT INTO pingchat_web_signup_cookie(digest,device_session,expires_at)
SELECT $1,id,expires_at FROM legacy`,[digest])
await db.exec(readFileSync('migrations/0038_web_login_requests.sql','utf8'))
const server=new PGLiteSocketServer({db,host:'127.0.0.1',port:55487})
await server.start()
try {
const child=spawn(process.env.QR_GO||'go',['test','./internal/httpapi','-run','TestQRIsolatedGateway|TestQRArtwork','-v','-count=1',process.env.QR_USB==='1'?'-timeout=10m':'-timeout=45s'],{stdio:'inherit',env:{...process.env,QR_LOCAL_TEST:'1',QR_LEGACY_COOKIE:legacyCookie,PINGCHAT_WEB_PROXY_KEY:randomBytes(32).toString('hex'),PINGCHAT_WEB_ALLOWED_ORIGIN:'https://pingchat.pro',PINGCHAT_QR_ISOLATED_QA:process.env.QR_SHARED_SESSION_TEST==='1'?'false':'true',PINGCHAT_QR_ENABLED:process.env.QR_SHARED_SESSION_TEST==='1'?'true':'false'}})
process.exitCode=await new Promise((resolve,reject)=>child.on('error',reject).on('exit',resolve))
} finally {await server.stop();await db.close()}
