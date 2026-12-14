package httpapi

import (
    "context"
    "encoding/json"
    "fmt"
    "net"
    "os"
    "strings"
    "testing"
    "time"

    "github.com/fasthttp/router"
    "github.com/go-playground/validator/v10"
    "github.com/jackc/pgx/v5/pgxpool"
    "github.com/valyala/fasthttp"
    "pingmessenger/internal/auth"
    "pingmessenger/internal/openim"
    "pingmessenger/internal/ratelimit"
)

type myPingFixtureOpenIM struct{openim.Client}
func (myPingFixtureOpenIM) ProvisionUser(context.Context,*openim.ProvisionUserRequest)(*openim.ProvisionUserResponse,error) {
    return &openim.ProvisionUserResponse{},nil
}
func TestWebMyPingSignupUsesExistingAppAccount(t *testing.T) {
    url:=os.Getenv("TEST_DATABASE_URL")
    redisURL:=os.Getenv("TEST_SIGNUP_REDIS_URL")
    if url=="" || redisURL=="" {t.Skip("requires isolated Postgres and Redis services")}
    cx,stop:=context.WithTimeout(context.Background(),30*time.Second);defer stop()
    pool,e:=pgxpool.New(cx,url);if e!=nil {t.Fatal(e)};defer pool.Close()
    limit,e:=ratelimit.NewRedis(redisURL);if e!=nil{t.Fatal(e)};defer limit.Close()
    mgr:=auth.NewTokenManager("isolated-myping-tests-not-for-production", "myping-test",time.Minute,time.Hour)
    a:=&API{db:pool,users:auth.NewUserRepository(pool),tokens:mgr,validate:validator.New(),limiter:limit,openIM:myPingFixtureOpenIM{},termsRequiredVersion:"test-terms"}
    r:=router.New()
    a.registerAuthRoutes(r)
    const origin="https://pingchat-stage.example.test"
    key:=strings.Repeat("k",43)
    a.registerWebMyPing(r,origin,key,true)
    id,_:=webQRSecret()
    username:="web"+strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(id[:12],"-","x"),"_","y"))
    // Sandbox peer differs per run to avoid exhausting the test limiter.
    peer:=fmt.Sprintf("2001:db8::%x", []byte(id[:2]))
    call:=func(method,path,from,pass,cookie,body string,want int)([]byte,string){
        t.Helper()
        var req fasthttp.Request
        req.SetRequestURI(path);req.Header.SetMethod(method);req.Header.SetContentType("application/json")
        req.Header.Set("X-PingChat-Web","v1");req.Header.Set("X-PingChat-Gateway",pass);req.Header.Set("X-PingChat-Client-IP",peer)
        if from!="" {req.Header.Set("Origin",from)}
        if cookie!=""{req.Header.SetCookie(webQRSessionCookie,cookie)}
        req.SetBodyString(body)
        var ctx fasthttp.RequestCtx
        ctx.Init(&req,&net.TCPAddr{IP:net.ParseIP("127.0.0.1"),Port:5000},nil)
        r.Handler(&ctx)
        if ctx.Response.StatusCode()!=want {t.Fatalf("%s %s: expected %d, got %d",method,path,want,ctx.Response.StatusCode())}
        ck:=&fasthttp.Cookie{};ck.SetKey(webQRSessionCookie)
        if !ctx.Response.Header.Cookie(ck) { return append([]byte(nil),ctx.Response.Body()...),"" }
        attrs:=strings.ToLower(ck.String())
        if !strings.Contains(attrs,"secure")||!strings.Contains(attrs,"httponly")||!strings.Contains(attrs,"samesite=strict") {t.Fatal("insecure web session")}
        return append([]byte(nil),ctx.Response.Body()...),string(ck.Value())
    }
    capability,_:=call("GET",webQRBase+"/capabilities","",key,"","",200)
    if !strings.Contains(string(capability),`"qr":false`) {t.Fatal("unrelated QR pairing was enabled")}
    call("POST",webQRBase+"/qr",origin,key,"","{}",404)
    password:="OnlyFixture-Password-2026"
    payload:=fmt.Sprintf(`{"username":%q,"password":%q,"acceptTerms":true}`,username,password)
    call("POST",webQRBase+"/auth/signup",origin,"invalid","",payload,403)
    call("POST",webQRBase+"/auth/signup","https://other.example.test",key,"",payload,403)
    call("POST",webQRBase+"/auth/signup",origin,key,"",strings.Replace(payload,"true","false",1),422)
    web,cookie:=call("POST",webQRBase+"/auth/signup",origin,key,"",payload,200)
    receipt:=map[string]string{}
    if json.Unmarshal(web,&receipt)!=nil || len(receipt)!=2 || !webMyPing.MatchString(receipt["myPing"])||!webQRKeySyntax.MatchString(cookie){
        t.Fatal("receipt missing or exposed unexpected data")
    }
    var uid,terms string
    if e:=pool.QueryRow(cx,"SELECT id::text,terms_accepted_version FROM users WHERE ping_id=$1",receipt["myPing"]).Scan(&uid,&terms);e!=nil||terms!="test-terms" {t.Fatal("canonical account or acceptance missing")}
    defer pool.Exec(context.Background(),"DELETE FROM users WHERE id=$1",uid)
    for _,device:=range []string{"android","ios"}{
        native,_:=call("POST","/v1/auth/login","","","",fmt.Sprintf(`{"ping_id":%q,"password":%q,"platform_id":%q}`,receipt["myPing"],password,device),200)
        var b map[string]any
        if json.Unmarshal(native,&b)!=nil||b["ping_id"]!=receipt["myPing"]||b["access_token"]==nil{
            t.Fatalf("%s sign-in did not recognize the Web-created MyPing",device)
        }
    }
    me,_:=call("GET",webQRBase+"/session","",key,cookie,"",200)
    if !strings.Contains(string(me),uid){t.Fatal("web and mobile account identity mismatch")}
    call("POST",webQRBase+"/auth/signup",origin,key,"",payload,409)
    call("DELETE",webQRBase+"/session",origin,key,cookie,"",204)
    call("GET",webQRBase+"/session","",key,cookie,"",401)
    t.Log("MYPING_SAME_ACCOUNT_OK web signup, iOS/Android API logins, canonical terms, isolated web logout")
}
