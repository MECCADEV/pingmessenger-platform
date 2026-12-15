import {handle} from './gateway.mjs'
import {PNG} from 'pngjs'
import jsQR from 'jsqr'
import assert from 'node:assert/strict'
const origin='https://pingchat.pro'
const env={...process.env,PINGCHAT_PLATFORM_ORIGIN:'https://fixture.invalid',PINGCHAT_WEB_GATEWAY_ENABLED:'true'}
const root=origin+'/api/pingchat/web/v1'
const local=process.env.LOCAL_ENDPOINT
const forward=(url,options)=>fetch(local+new URL(url).pathname,options)
async function web(method,path,cookie='',expected=200){
 const request=new Request(root+path,{method,headers:{Origin:origin,'CF-Connecting-IP':'127.0.0.1','X-PingChat-Web':'v1','Content-Type':'application/json',Cookie:cookie},body:method==='POST'?'{}':undefined})
 const response=await handle(request,env,forward)
 assert.equal(response.status,expected,path+' returned '+response.status)
 return {data:expected===204?{}:await response.json(),cookies:response.headers.getSetCookie().map(x=>x.split(';')[0])}
}
async function issue(){
 const {data,cookies}=await web('POST','/qr')
 assert.equal(data.proof,undefined)
 const png=PNG.sync.read(Buffer.from(data.png.split(',')[1],'base64'))
 const qr=jsQR(new Uint8ClampedArray(png.data),png.width,png.height)
 const [,id,proof]=qr.data.match(/^pingchat:\/\/web-login\/([a-f0-9-]{36})\/([\w-]{43})$/)
 return {path:'/qr/'+data.id,cookie:cookies[0],decision:async(approve,expected=200)=>{
 const response=await fetch(local+'/v1/auth/qr/decision',{method:'POST',headers:{'content-type':'application/json',Authorization:expected===401?'':'Bearer '+process.env.FIXTURE_ACCESS},body:JSON.stringify({id,proof,approve})})
 assert.equal(response.status,expected,'decision')
 }}
}
const a=await issue(),b=await issue()
await a.decision(true,401)
assert.equal((await web('GET',a.path,a.cookie)).data.state,'pending')
await a.decision(true)
assert.equal((await web('GET',a.path,a.cookie)).data.state,'approved')
await web('POST',a.path+'/exchange',b.cookie,409)
const result=await web('POST',a.path+'/exchange',a.cookie)
const session=result.cookies.find(x=>x.startsWith('__Host-pingchat-web-session='))
assert.equal((await web('GET','/session',session)).data.authenticated,true)
await web('POST',a.path+'/exchange',a.cookie,409)
await web('DELETE','/session',session,204)
await web('GET','/session',session,401)
await b.decision(false)
await web('POST',b.path+'/exchange',b.cookie,409)
const c=await issue()
await web('DELETE',c.path,c.cookie)
await c.decision(true,409)
console.log('PASS PNG, mobile auth, approve, reject, cancel, browser isolation, reuse, session, logout')
import {createApi,qrDetails,signedIn} from './api.mjs'
const jar=new Map()
const api=createApi(async (path,options)=>{
 const headers={...options.headers,Origin:origin,'CF-Connecting-IP':'127.0.0.1',Cookie:[...jar.values()].join('; ')}
 const response=await handle(new Request(origin+path,{...options,headers}),env,forward)
 for(const line of response.headers.getSetCookie()){
   const pair=line.split(';')[0]
   jar.set(pair.split('=')[0],pair)
 }
 return response
})
assert.equal((await api.capabilities()).qr,true)
const issued=qrDetails(await api.createQr())
const picture=PNG.sync.read(Buffer.from(issued.png.split(',')[1],'base64'))
const scanned=jsQR(new Uint8ClampedArray(picture.data),picture.width,picture.height)
const [id,proof]=scanned.data.split('/').slice(-2)
const decision=await fetch(local+'/v1/auth/qr/decision',{method:'POST',headers:{'content-type':'application/json',Authorization:'Bearer '+process.env.FIXTURE_ACCESS},body:JSON.stringify({id,proof,approve:true})})
assert.equal(decision.status,200)
assert.equal((await api.pollQr(issued.id)).state,'approved')
assert.equal((await api.exchangeQr(issued.id)).completed,true)
assert.equal(signedIn(await api.session()).displayName,'fixture')
console.log('PASS PC createApi / qrDetails / poll / exchange / signedIn')

if(process.env.QR_SHARED_SESSION_TEST==='1'){
 const cookie='__Host-pingchat-web-session='+process.env.QR_LEGACY_COOKIE
 assert.equal((await web('GET','/session',cookie)).data.user.displayName,'fixture')
 await web('DELETE','/session',cookie,204)
 await web('GET','/session',cookie,401)
 console.log('PASS pre-migration MyPing session remains valid and can log out')
}
