const base='/api/pingchat/web/v1';
const room='[A-Za-z0-9_-]{1,128}';
const roomPath=end=>new RegExp('^/conversations/'+room+'/'+end+'$');
const routes={
  GET: [/^\/capabilities$/,/^\/session$/,/^\/qr\/[A-Za-z0-9_-]{43}$/,/^\/conversations$/,/^\/events$/,roomPath('messages')],
  POST: [/^\/auth\/(login|signup|mfa)$/,/^\/qr$/,/^\/qr\/[A-Za-z0-9_-]{43}\/exchange$/,/^\/conversations$/,roomPath('messages'),roomPath('read')],
  DELETE: [/^\/session$/,/^\/qr\/[A-Za-z0-9_-]{43}$/],
};
const cookieOK=/^__Host-pingchat-web-(pair|session|mfa)=[A-Za-z0-9_-]{0,43}$/;
const json=(status,code)=>new Response(JSON.stringify({code}),{status,headers:{
  'Content-Type':'application/json; charset=utf-8','Cache-Control':'no-store','X-Content-Type-Options':'nosniff',
}});
const safeOrigin=raw=>{
  try {const u=new URL(raw);return u.protocol==='https:' && u.origin===raw?u:null;} catch{return null;}
};
function allSetCookies(headers){
  if(typeof headers.getSetCookie==='function') return headers.getSetCookie();
  if(typeof headers.getAll==='function')return headers.getAll('Set-Cookie');
  return headers.has('Set-Cookie')?null:[];
}
const allowedCookie=line=>{
  const [pair,...attrs]=line.split(';').map(x=>x.trim());
  const a=attrs.map(x=>x.toLowerCase());
  return cookieOK.test(pair)&&a.includes('secure')&&a.includes('httponly')&&a.includes('samesite=strict')&&a.includes('path=/')&&!a.some(x=>x.startsWith('domain='));
};
export async function handle(request,env,fetcher=fetch){
  const url=new URL(request.url), from=safeOrigin(env.PINGCHAT_WEB_ALLOWED_ORIGIN), to=safeOrigin(env.PINGCHAT_PLATFORM_ORIGIN);
  if(!from||!to||url.origin!==from.origin||from.origin===to.origin||env.PINGCHAT_WEB_GATEWAY_ENABLED!=='true'){
    return json(503,'WEB_UNAVAILABLE');
  }
  const path=url.pathname.slice(base.length);
  if(!url.pathname.startsWith(base+'/')||!routes[request.method]?.some(pattern=>pattern.test(path))){
    return json(404,'WEB_ROUTE_NOT_FOUND');
  }
  const method=request.method, origin=request.headers.get('Origin');
  const entries=[...url.searchParams];
  const cursorShape=path==='/events'?/^[a-f0-9]{64}$/:roomPath('messages').test(path)?/^[1-9][0-9]{0,17}$/:null;
  if(entries.length&&(method!=='GET'||entries.length!==1||entries[0][0]!=='cursor'||!cursorShape?.test(entries[0][1])))return json(400,'WEB_CURSOR_INVALID');
  const query=entries.length?'?'+new URLSearchParams(entries):'';
  if(request.headers.get('X-PingChat-Web')!=='v1'||(origin&&origin!==from.origin)||(method!=='GET'&&origin!==from.origin)){
    return json(403,'WEB_ORIGIN_REQUIRED');
  }
  const headers=new Headers({'Accept':'application/json','X-PingChat-Web':'v1'});
  if(origin)headers.set('Origin',origin);
  const site=request.headers.get('Sec-Fetch-Site');
  if(site){
    if(site==='cross-site')return json(403,'WEB_ORIGIN_REQUIRED');
    headers.set('Sec-Fetch-Site',site);
  }
  // Terminate browser headers here; only the Cloudflare-provided peer is signed.
  const address=request.headers.get('CF-Connecting-IP'), secret=env.PINGCHAT_WEB_PROXY_KEY;
  if(typeof secret!=='string'||!/^[0-9a-f]{64}$/i.test(secret)||!address||!/^[0-9a-f:.]{3,45}$/i.test(address)){
    return json(503,'WEB_GATEWAY_UNAVAILABLE');
  }
  const epoch=String(Math.floor(Date.now()/1000));
  try{
    const enc=new TextEncoder(), bytes=Uint8Array.from(secret.match(/../g),s=>parseInt(s,16));
    const key=await crypto.subtle.importKey('raw',bytes,{name:'HMAC',hash:'SHA-256'},false,['sign']);
    const message=['pingchat-web-v1',epoch,method,url.pathname,query.slice(1),address].join('\n');
    const mac=await crypto.subtle.sign('HMAC',key,enc.encode(message));
    headers.set('X-PingChat-Proxy-Time',epoch);
    headers.set('X-PingChat-Proxy-Peer',address);
    headers.set('X-PingChat-Proxy-MAC',Array.from(new Uint8Array(mac),b=>b.toString(16).padStart(2,'0')).join(''));
  }catch{return json(503,'WEB_GATEWAY_UNAVAILABLE');}
  const cookies=(request.headers.get('Cookie')||'').split(';').map(x=>x.trim()).filter(c=>cookieOK.test(c));
  if(cookies.length){
    const names=cookies.map(x=>x.split('=')[0]);
    if(new Set(names).size!==names.length)return json(400,'WEB_COOKIE_INVALID');
    headers.set('Cookie',cookies.join('; '));
  }
  let body;
  if(method==='POST'){
    if(!/^application\/json(?:\s*;|$)/i.test(request.headers.get('Content-Type')||''))return json(415,'WEB_JSON_REQUIRED');
    const stream=request.body?.getReader();if(!stream)return json(400,'WEB_BODY_REQUIRED');
    const chunks=[];let size=0;
    try{
      while(true){
        const q=await stream.read();if(q.done)break;
        size+=q.value.byteLength;
        if(size>(roomPath('messages').test(path)?19000:2048)){await stream.cancel();return json(413,'WEB_BODY_TOO_LARGE');}
        chunks.push(q.value);
      }
    }catch{return json(400,'WEB_BODY_INVALID');}
    body=new Uint8Array(size);
    let offset=0;
    for(const c of chunks){body.set(c,offset);offset+=c.byteLength;}
    headers.set('Content-Type','application/json');
  }
  let response;
  try{
    response=await fetcher(to.origin+url.pathname+query,{method,headers,body,redirect:'manual',signal:AbortSignal.timeout(path==='/events'?13500:10500)});
  }catch{return json(503,'WEB_UPSTREAM_UNAVAILABLE');}
  if(response.status>=300&&response.status<400)return json(502,'WEB_UPSTREAM_REDIRECT');
  const ct=response.headers.get('Content-Type')||'';
  if(response.status!==204&&!/^application\/json(?:\s*;|$)/i.test(ct))return json(502,'WEB_UPSTREAM_INVALID');
  const responseHeaders=new Headers({'Cache-Control':'no-store','X-Content-Type-Options':'nosniff','Referrer-Policy':'no-referrer'});
  if(ct)responseHeaders.set('Content-Type',ct);
  const retry=response.headers.get('Retry-After');
  if(response.status===429&&/^[0-9]{1,5}$/.test(retry||''))responseHeaders.set('Retry-After',retry);
  const set=allSetCookies(response.headers);
  if(!set||set.some(line=>!allowedCookie(line)))return json(502,'WEB_UPSTREAM_COOKIE_INVALID');
  for(const line of set)responseHeaders.append('Set-Cookie',line);
  return new Response(response.status===204?null:response.body,{status:response.status,headers:responseHeaders});
}
export function onRequest({request,env}){return handle(request,env)}
