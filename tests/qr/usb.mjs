import {createServer} from 'node:http'
import {readFileSync} from 'node:fs'
import {handle} from './gateway.mjs'
const origin='https://pingchat.pro'
const env={...process.env,PINGCHAT_PLATFORM_ORIGIN:'https://fixture.invalid',PINGCHAT_WEB_GATEWAY_ENABLED:'true'}
const base='/api/pingchat/web/v1/'
const upstream=process.env.LOCAL_ENDPOINT
const page=`<!doctype html><meta charset=utf-8><title>PingChat USB QA</title>
<style>body{font:20px system-ui;text-align:center}img{width:340px;display:block;margin:auto}button{font:inherit;padding:10px}</style>
<h1>PingChat USB QA</h1><p id="message">QR 발급 중</p><img hidden id="picture"><button id="stop">취소</button>
<script type="module">
import {createApi,qrDetails,signedIn} from '/api.mjs'
const api=createApi()
const note=document.querySelector('#message'), img=document.querySelector('#picture')
async function run(){
 const qr=qrDetails(await api.createQr())
 img.src=qr.png
 img.hidden=false
 note.textContent='USB QA에서 스캔 후 승인하세요'
 document.querySelector('#stop').onclick=async()=>{await api.cancelQr(qr.id)}
 while(Date.now()<qr.expiresAt){
 await new Promise(resolve=>setTimeout(resolve,1200))
 const {state}=await api.pollQr(qr.id)
 if(state==='pending')continue
 if(state==='approved' && (await api.exchangeQr(qr.id)).completed){
 const user=signedIn(await api.session())
 if(user?.displayName==='fixture'){note.textContent='로그인 완료 · fixture';return}
 throw Error()
 }
 note.textContent=state;return
 }
 note.textContent='만료'
}
run().catch(()=>note.textContent='검수 실패').finally(()=>{img.remove();document.querySelector('#stop').remove()})
</script>`
function start(port,handler){
 const server=createServer((req,res)=>{
 res.setHeader('Cache-Control','no-store')
 res.setHeader('X-Frame-Options','DENY')
 if(req.headers.host!=='127.0.0.1:'+port){res.writeHead(403).end();return}
 handler(req,res).catch(()=>res.writeHead(502).end())
 })
 server.listen(port,'127.0.0.1')
 return server
}
const phone=start(18582,async(req,res)=>{
 if(req.method!=='POST'||req.headers.origin)return res.writeHead(403).end()
 if(req.url==='/fixture-session'&&req.headers['x-fixture']==='usb')return res.end(process.env.FIXTURE_ACCESS)
 if(req.url!=='/v1/auth/qr/decision')return res.writeHead(404).end()
 let body=''
 for await(const chunk of req){body+=chunk;if(body.length>2048)return res.writeHead(413).end()}
 const reply=await fetch(upstream+req.url,{method:'POST',headers:{Authorization:req.headers.authorization||'','Content-Type':'application/json'},body})
 res.writeHead(reply.status,{'Content-Type':'application/json'}).end(await reply.text())
})
const pc=start(18581,async(req,res)=>{
 const path=new URL(req.url,'http://127.0.0.1').pathname
 const files=['/pc/service/','/pc/service/client.mjs','/pc/service/locale.mjs','/pc/service/locale-packs.mjs','/pc/service/api.mjs','/pc/service/chat-translation.mjs','/pc/service/service.css','/pc/service/entry-v6.css','/brand-motion.css','/pc/icon-192.png','/favicon.ico','/ghost.svg','/pc/service/entry-pattern-v8.svg']
 if(req.method==='GET' && files.includes(path) && process.env.QR_VIEW){
   const file=path.endsWith('/')?path+'index.html':path
   const type={html:'text/html',css:'text/css',mjs:'text/javascript',png:'image/png',ico:'image/x-icon',svg:'image/svg+xml'}[file.split('.').pop()]
   res.setHeader('Content-Type',type)
   return res.end(readFileSync(process.env.QR_VIEW+file))
 }
 if(req.url==='/')return res.writeHead(200,{'Content-Type':'text/html;charset=utf-8'}).end(page)
 if(req.url==='/api.mjs')return res.writeHead(200,{'Content-Type':'text/javascript'}).end(readFileSync(new URL('./api.mjs',import.meta.url)))
 if(!req.url.startsWith(base)||req.headers['x-pingchat-web']!=='v1'||req.headers['sec-fetch-site']!=='same-origin'||(req.method!=='GET'&&req.headers.origin!=='http://127.0.0.1:18581'))return res.writeHead(403).end()
 const request=new Request(origin+req.url,{method:req.method,headers:{Origin:origin,'X-PingChat-Web':'v1','CF-Connecting-IP':'127.0.0.1',Cookie:req.headers.cookie||'','Content-Type':'application/json'},body:req.method==='POST'?'{}':undefined})
 const reply=await handle(request,env,(url,opts)=>fetch(upstream+new URL(url).pathname,opts))
 res.writeHead(reply.status,{'Set-Cookie':reply.headers.getSetCookie(),'Content-Type':'application/json'}).end(await reply.text())
})
setTimeout(()=>{pc.close();phone.close()},Number(process.env.QR_USB_SECONDS||480)*1000)
