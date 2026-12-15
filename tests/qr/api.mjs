const ROOT = '/api/pingchat/web/v1';
const features = [
  'qr','webAuth','chats','directTextOnly','attachments','friends','friendRequests','nearby','communities',
  'calls','push','account','sessions','locale','invites','chatSearch'
];
const id = value => {
  if (typeof value !== 'string' || !/^[A-Za-z0-9_-]{1,128}$/.test(value)) throw new TypeError('잘못된 식별자입니다.');
  return value;
};
const cursorQuery = value => value ? '?' + new URLSearchParams({cursor: String(value)}) : '';
function isObject(value) { return !!value && typeof value === 'object' && !Array.isArray(value); }
export class ServiceError extends Error {
  constructor(status, code) {
    super(status === 401 ? '다시 로그인해 주세요.' :
      status === 429 ? '잠시 후 다시 시도해 주세요.' :
      status === 503 ? '아직 핑챗 서버에 연결되지 않았습니다.' :
      status === 0 ? '연결이 끊겼습니다. 다시 시도해 주세요.' : '처리를 완료하지 못했습니다.');
    this.status = status;
    this.code = code;
  }
}
export function createApi(fetcher = globalThis.fetch.bind(globalThis)) {
  async function request(path, {method = 'GET', data, signal, optional = false, timeout = 12000} = {}) {
    const headers = {Accept:'application/json','X-PingChat-Web':'v1'};
    const options = {method, headers, credentials:'same-origin', cache:'no-store',
      redirect:'error', referrerPolicy:'no-referrer', signal:signal ?
      AbortSignal.any([signal, AbortSignal.timeout(timeout)]) : AbortSignal.timeout(timeout)};
    if (data instanceof FormData) options.body = data;
    else if (data !== undefined) {
      headers['Content-Type'] = 'application/json';
      options.body = JSON.stringify(data);
    }
    let response;
    try { response = await fetcher(ROOT + path, options); }
    catch { if (signal?.aborted) throw signal.reason; throw new ServiceError(0, 'NETWORK'); }
    if (optional && [404,501,503].includes(response.status)) return null;
    if (!response.ok) throw new ServiceError(response.status, 'REQUEST_FAILED');
    if (response.status === 204) return null;
    if (!/^application\/json(?:\s*;|$)/i.test(response.headers.get('Content-Type') || '')) {
      if (optional) return null;
      throw new ServiceError(502, 'INVALID_RESPONSE');
    }
    const result = await response.json().catch(() => null);
    if (!isObject(result)) {
      if (optional) return null;
      throw new ServiceError(502, 'INVALID_RESPONSE');
    }
    return result;
  }
  const get = (route, options) => request(route, options);
  const send = (route, method, data, options) => request(route,{...options,method,data});
  const chat = (room, suffix = '') => '/conversations/' + id(room) + suffix;
  return Object.freeze({
    async capabilities() {
      const response = await get('/capabilities',{optional:true,timeout:6500});
      if (response?.version !== 1 || response.ready !== true || (response.features?.qr !== true && response.features?.webAuth !== true)) return null;
      return Object.freeze(Object.fromEntries(features.map(key => [key, response.features[key] === true])));
    },
    async session() {
      try { return await get('/session'); }
      catch (e) { if (e instanceof ServiceError && e.status === 401) return null; throw e; }
    },
    signupCredentials: (username,password,acceptTerms) => send('/auth/signup','POST',{username:username.normalize('NFC').trim(),password,acceptTerms:acceptTerms===true}),
    loginCredentials: (username,password) => send('/auth/login','POST',{username:username.normalize('NFC').trim(),password}),
    verifyCredentials: code => send('/auth/mfa','POST',{code}),
    createQr: signal => send('/qr','POST',{}, {signal}),
    pollQr: (key, signal) => get('/qr/' + id(key),{signal}),
    exchangeQr: (key, signal) => send('/qr/' + id(key) + '/exchange','POST',{}, {signal}),
    cancelQr: key => send('/qr/' + id(key),'DELETE'),
    logout: () => send('/session','DELETE'),
    conversations: cursor => get('/conversations'+cursorQuery(cursor)),
    messages: (room, cursor) => get(chat(room,'/messages')+cursorQuery(cursor)),
    searchMessages: (room, query, cursor, signal) => {
      const q=String(query).normalize('NFC').trim();
      if(q.length<1||q.length>120)throw new TypeError('검색어는 1~120자입니다.');
      return send(chat(room,'/messages/search'),'POST',{query:q,...(cursor ? {cursor:String(cursor)} : {})},{signal});
    },
    events: (cursor, signal) => get('/events'+cursorQuery(cursor),{signal,timeout:30000}),
    sendMessage: (room, {text = '', attachmentId, clientId, replyTo}) => {
      const body = {text:String(text).trim(), clientId:id(clientId)};
      if (body.text.length > 4000 || (!body.text && !attachmentId)) throw new TypeError('내용 또는 파일을 확인해 주세요.');
      if (attachmentId) body.attachmentId = id(attachmentId);
      if (replyTo) body.replyTo = id(replyTo);
      return send(chat(room,'/messages'),'POST',body);
    },
    read: (room,seq) => send(chat(room,'/read'),'POST',Number.isSafeInteger(seq) && seq > 0 ? {seq} : {}),
    startChat: person => send('/conversations','POST',{personId:id(person)}),
    roomSettings: (room, values) => send(chat(room,'/settings'),'PATCH',values),
    reaction: (room, message, value) => send(chat(room,'/messages/'+id(message)+'/reaction'),'PUT',{value}),
    upload: (room, file, clientId) => {
      if (!file || !Number.isFinite(file.size) || file.size < 1 || file.size > 20 * 1024 * 1024) throw new TypeError('파일은 20MB 이하로 선택해 주세요.');
      const form = new FormData();
      form.append('conversationId',id(room)); form.append('clientId', id(clientId)); form.append('file',file);
      return send('/attachments','POST',form,{timeout:90000});
    },
    download: attachment => ROOT+'/attachments/'+id(attachment)+'/download',
    friends: cursor => get('/friends'+cursorQuery(cursor)),
    searchFriend: (by, query, signal) => {
      const value = String(query).normalize('NFC').trim();
      if (by === 'myping' ? !/^\d{12}$/.test(value) : by !== 'nickname' || value.length < 1 || value.length > 60)
        throw new TypeError(by === 'myping' ? '마이핑은 숫자 12자리입니다.' : '닉네임을 확인해 주세요.');
      return send('/friends/search','POST',{by,query:value},{signal});
    },
    friendRequests: () => get('/friend-requests'),
    friendRequest: person => send('/friend-requests','POST',{personId:id(person)}),
    respondFriend: (key, accept) => send('/friend-requests/'+id(key),'PATCH',{accept:accept === true}),
    invite: () => send('/invites','POST',{}),
    nearby: (latitude, longitude, meters) => {
      if (!Number.isFinite(latitude) || Math.abs(latitude) > 90 || !Number.isFinite(longitude) || Math.abs(longitude) > 180 || ![1,100,1000,5000,10000].includes(meters)) throw new TypeError('위치 또는 검색 반경을 확인해 주세요.');
      return send('/nearby/search','POST',{latitude,longitude,meters});
    },
    communities: cursor => get('/communities'+cursorQuery(cursor)),
    membership: (key, join) => send('/communities/'+id(key)+'/membership',join ? 'PUT' : 'DELETE',join ? {} : undefined),
    call: (room, kind) => {
      if (!['voice','video'].includes(kind)) throw new TypeError('통화 유형을 확인해 주세요.');
      return send(chat(room,'/calls'),'POST',{kind});
    },
    joinCall: call => ROOT+'/calls/'+id(call)+'/join',
    account: () => get('/account/settings'),
    saveAccount: fields => send('/account/settings','PATCH',fields),
    sessions: () => get('/account/sessions'),
    revokeSession: key => send('/account/sessions/'+id(key),'DELETE'),
    locale: () => get('/locale'),
    pushKey: () => get('/push/key'),
    subscribe: subscription => send('/push/subscription','PUT',{subscription}),
    unsubscribe: endpoint => send('/push/subscription','DELETE',{endpoint})
  });
}
export function qrDetails(value) {
  const expiresAt = Date.parse(value?.expiresAt), remaining = expiresAt - Date.now();
  if (!Number.isFinite(remaining) || remaining <= 0 || remaining > 180000 ||
      !/^data:image\/png;base64,[A-Za-z0-9+/]{1,98304}={0,2}$/.test(value?.png ?? '')) throw new ServiceError(502,'INVALID_QR');
  return {id:id(value.id),png:value.png,expiresAt};
}
export function signedIn(value) {
  if (value?.authenticated !== true || !isObject(value.user)) return null;
  try { return {id:id(value.user.id),displayName:String(value.user.displayName ?? '').slice(0,100)}; }
  catch { return null; }
}
export function entries(value) { return Array.isArray(value?.items) ? value.items : []; }
export function identifier(value) { try { return id(value); } catch { return null; } }
