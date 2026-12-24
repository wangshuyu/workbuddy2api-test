package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/json"
	"fmt"
	"github.com/wangshuyu/workbuddy2api-test/internal/auth"
	"github.com/wangshuyu/workbuddy2api-test/internal/upstream"

	"io"
	"log"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed index.html
var page []byte

type obj = map[string]any

var up = upstream.New()
var mu, signMu, loginMu sync.Mutex
var pool = map[string]*auth.Auth{}
var preferred string

// Caller holds mu. An empty ID restores round-robin selection.
func savePreference(id string) error {
	if err := os.WriteFile("preferred.tmp", []byte(id), 0600); err != nil {
		return err
	}
	if err := os.Rename("preferred.tmp", "preferred"); err != nil {
		return err
	}
	preferred = id
	return nil
}

func routeAccounts() []*auth.Auth {
	mu.Lock()
	first := pool[preferred]
	list := sortedAccounts(first)
	mu.Unlock()
	if len(list) == 0 && first == nil {
		return nil
	}
	offset := int(next.Add(1)-1) % max(1, len(list))
	ordered := make([]*auth.Auth, 0, len(list)+1)
	if first != nil {
		ordered = append(ordered, first)
	}
	ordered = append(ordered, list[offset:]...)
	return append(ordered, list[:offset]...)
}

var next atomic.Uint64
var events = []string{}
var key, pass, session, flow string
var adminEmail string
var loginSlots = make(chan struct{}, 2)
var until time.Time
var zone = time.FixedZone("CST", 8*3600)

func secret() string { b := make([]byte, 20); rand.Read(b); return fmt.Sprintf("%x", b) }
func event(s string) {
	mu.Lock()
	defer mu.Unlock()
	line := time.Now().In(zone).Format("01-02 15:04:05") + "  " + s
	events = append([]string{line}, events[:min(199, len(events))]...)
	b, _ := json.Marshal(events)
	if os.WriteFile("events.tmp", b, 0600) == nil {
		os.Rename("events.tmp", "events.json")
	}
}
func reply(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}
func fail(w http.ResponseWriter, n int, s string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(n)
	reply(w, obj{"error": obj{"message": s}})
}
func same(a, b string) bool { return b != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }
func snapshot() []*auth.Auth {
	mu.Lock()
	defer mu.Unlock()
	return sortedAccounts(nil)
}
func sortedAccounts(exclude *auth.Auth) []*auth.Auth {
	out := []*auth.Auth{}
	for _, a := range pool {
		if a == exclude {
			continue
		}
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].FilePath < out[j].FilePath })
	return out
}
func stamp(a *auth.Auth) string { b, _ := os.ReadFile(a.FilePath + ".day"); return string(b) }
func check(force bool) {
	if !signMu.TryLock() {
		return
	}
	defer signMu.Unlock()
	t := time.Now().In(zone)
	day := t.Format("2006-01-02")
	for _, a := range snapshot() {
		if stamp(a) == day {
			continue
		}
		if !force && t.Hour() < 9 {
			continue
		}
		err := up.RefreshTokenIfNeeded(a, 2*time.Hour)
		if err == nil {
			var rec upstream.CheckinReceipt
			rec, err = up.CheckinReceipt(a)
			if rec.State == upstream.CheckinPending {
				event(a.Nickname + " · 签到处理中")
				continue
			}
		}
		if err == nil || upstream.IsAlreadyCheckin(err) {
			if os.WriteFile(a.FilePath+".day", []byte(day), 0600) != nil {
				event("签到日期保存失败")
			}
			event(a.Nickname + " · 今日已签到")
		} else {
			event(a.Nickname + " · 签到失败，请检查账号")
		}
	}
}
func add(raw []byte) error {
	var x obj
	if json.Unmarshal(raw, &x) != nil {
		return fmt.Errorf("json")
	}
	exp, _ := x["expires_in"].(float64)
	b, _ := json.Marshal(obj{"account": obj{"uid": x["uid"], "enterpriseId": x["enterprise_id"], "nickname": x["nickname"]}, "auth": obj{"accessToken": x["access_token"], "refreshToken": x["refresh_token"], "expiresAt": time.Now().Unix() + int64(exp), "domain": x["domain"], "realm": x["realm"]}})
	a, e := auth.Parse(b)
	if e != nil || a.UID == "" || a.AccessToken == "" {
		return fmt.Errorf("account")
	}
	id := fmt.Sprintf("%x", sha256.Sum256([]byte(a.Realm()+":"+a.UID)))[:20]
	a.FilePath = "accounts/" + id + ".json"
	mu.Lock()
	defer mu.Unlock()
	if e = os.WriteFile(a.FilePath+".tmp", b, 0600); e != nil {
		return e
	}
	if e = os.Rename(a.FilePath+".tmp", a.FilePath); e != nil {
		return e
	}
	pool[id] = a
	return nil
}
func oauth(w http.ResponseWriter, r *http.Request, start bool) {
	loginMu.Lock()
	defer loginMu.Unlock()
	op := "poll"
	if start {
		op = "url"
		flow = secret()
	} else if !same(r.Header.Get("X-Flow"), flow) {
		fail(w, 409, "授权已更新，请重新添加")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	exe, _ := os.Executable()
	cmd := exec.CommandContext(ctx, exe, "--site=cn", op)
	cmd.Env = append(os.Environ(), "TMPDIR="+filepath.Dir(stateFile), "WBLITE_LOGIN_DIR="+filepath.Dir(stateFile))
	b, e := cmd.Output()
	if e != nil {
		if ex, ok := e.(*exec.ExitError); ok && !start && strings.Contains(string(ex.Stderr), "waiting for login") {
			reply(w, obj{"pending": true})
			return
		}
		event("授权未完成，请重新添加")
		fail(w, 502, "授权失败，请重试")
		return
	}
	if start {
		u, e := url.Parse(strings.TrimSpace(string(b)))
		if e != nil || u.Scheme != "https" {
			fail(w, 502, "授权地址异常")
			return
		}
		reply(w, obj{"url": u.String(), "flow": flow})
		return
	}
	flow = ""
	if add(b) != nil {
		fail(w, 500, "账号保存失败")
		return
	}
	event("账号授权成功")
	go check(true)
	reply(w, obj{"ok": true})
}
func api(w http.ResponseWriter, r *http.Request) {
	modelAPI(w, r, false)
}

// Console requests have already passed the administrator session check.
func modelAPI(w http.ResponseWriter, r *http.Request, console bool) {
	started := time.Now()
	rec := requestEntry{Time: started.In(zone).Format("2006-01-02 15:04:05"), Method: "其他", Path: "/v1/…", Status: 200}
	if r.Method == "GET" || r.Method == "POST" || r.Method == "OPTIONS" {
		rec.Method = r.Method
	}
	switch r.URL.Path {
	case "/v1/models", "/v1/chat/completions", "/v1/responses", "/v1/messages", "/v1/embeddings":
		rec.Path = r.URL.Path
	}
	defer func() {
		rec.Millis = time.Since(started).Milliseconds()
		if r.Context().Err() == context.DeadlineExceeded {
			rec.Note = "请求超时"
		} else if r.Context().Err() != nil {
			rec.Note = "客户端断开"
		}
		recordRequest(rec)
	}()
	reject := func(status int, msg string) {
		rec.Status = status
		rec.Note = msg
		fail(w, status, msg)
	}
	if !console && !same(r.Header.Get("Authorization"), "Bearer "+key) {
		reject(401, "Invalid API key")
		return
	}
	models := r.URL.Path == "/v1/models" && r.Method == "GET"
	var q struct {
		Model    string
		Stream   bool
		Messages []json.RawMessage
	}
	var body []byte
	if console {
		models = r.URL.Path == "/models"
		if models {
			rec.Method, rec.Path = "GET", "/v1/models"
		} else {
			rec.Path, rec.Mode = "/v1/chat/completions", "测试"
			var input struct{ Model string }
			if json.NewDecoder(r.Body).Decode(&input) != nil || strings.TrimSpace(input.Model) == "" || len(input.Model) > 160 {
				reject(400, "模型 ID 无效")
				return
			}
			q.Model = input.Model
			rec.Model = safeLabel(q.Model)
			body, _ = json.Marshal(obj{"model": q.Model, "messages": []obj{{"role": "user", "content": "Reply only with OK."}}, "max_tokens": 32, "stream": false})
		}
	} else if !models {
		if r.URL.Path != "/v1/chat/completions" || r.Method != "POST" {
			reject(404, "Unknown endpoint")
			return
		}
		var err error
		body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, 12<<20))
		if err != nil || json.Unmarshal(body, &q) != nil || len(q.Messages) == 0 || q.Model == "" {
			reject(400, "Invalid chat request")
			return
		}
		rec.Model = safeLabel(q.Model)
		rec.Mode = "普通"
		if q.Stream {
			rec.Mode = "流式"
		}
	}
	list := routeAccounts()
	if len(list) == 0 {
		reject(503, "请先添加账号")
		event("API · 尚未添加账号")
		return
	}
	for i, a := range list {
		if r.Context().Err() == context.DeadlineExceeded {
			reject(504, "请求超时")
			return
		}
		rec.Account = safeLabel(a.Nickname)
		if rec.Account == "" {
			rec.Account = safeLabel(a.UID)
		}
		rec.Attempts = i + 1
		if up.RefreshTokenIfNeeded(a, 10*time.Minute) != nil {
			event(a.Nickname + " · 令牌刷新失败")
			continue
		}
		if models {
			ms, e := up.FetchModels(a)
			if e != nil || len(ms) == 0 {
				continue
			}
			data := []obj{}
			for _, m := range ms {
				if m.ID == "fast-model" || m.ID == "balanced-model" || m.ID == "deep-model" {
					continue
				}
				item := obj{"id": m.ID, "object": "model", "owned_by": "codebuddy"}
				if console {
					item["vendor"] = m.Vendor
					item["name"] = m.Name
				}
				data = append(data, item)
			}
			result := obj{"object": "list", "data": data}
			if console {
				result["account"] = a.Nickname
			}
			reply(w, result)
			event(a.Nickname + " · 获取模型列表")
			return
		}
		t := time.Now()
		rc, status, _, e := up.ChatStreamContext(r.Context(), a, body, "", upstream.ChatMeta{Model: q.Model, ConversationRequestID: secret()}, nil)
		if e != nil || status != 200 || rc == nil {
			if rc != nil {
				rc.Close()
			}
			event(fmt.Sprintf("%s · 上游请求失败 %d", a.Nickname, status))
			if r.Context().Err() == context.DeadlineExceeded {
				reject(504, "请求超时")
				return
			}
			if r.Context().Err() != nil {
				rec.Status = 499
				return
			}
			if status == 400 {
				reject(400, "上游拒绝了请求，请检查模型和参数")
				return
			}
			continue
		}
		defer rc.Close()
		if q.Stream {
			e = upstream.Stream(w, rc)
		} else {
			var v obj
			v, e = upstream.Aggregate(rc)
			if console && e == nil && upstream.EmptyCompletion(v) {
				reject(502, "模型返回了空响应")
				return
			}
			if console && e == nil {
				reply(w, obj{"ok": true, "ms": time.Since(started).Milliseconds(), "account": a.Nickname})
			} else if e == nil {
				reply(w, v)
			} else {
				reject(502, "上游响应不完整")
			}
		}
		result := "成功"
		if e != nil {
			result = "中断"
			if q.Stream {
				rec.Note = "流式响应中断"
			}
		}
		event(fmt.Sprintf("%s · 对话%s · %d ms", a.Nickname, result, time.Since(t).Milliseconds()))
		return
	}
	reject(502, "暂无可用账号，请检查授权或配额")
}
func serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.URL.Path == "/bootstrap" && r.Method == "GET" {
		reply(w, obj{"setup": needsSetup.Load(), "code": needsSetup.Load() && setupCode != "", "version": version})
		return
	}
	if r.URL.Path == "/setup" && r.Method == "POST" && r.Header.Get("X-Lite") == "1" {
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		setupHandler(w, r)
		return
	}
	if needsSetup.Load() && r.URL.Path != "/" {
		fail(w, 503, "请完成首次初始化")
		return
	}
	if strings.HasPrefix(r.URL.Path, "/v1/") {
		api(w, r)
		return
	}
	if r.URL.Path == "/" && r.Method == "GET" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(page)
		return
	}
	if r.Method != "POST" || r.Header.Get("X-Lite") != "1" {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	mu.Lock()
	stored := pass
	email := adminEmail
	mu.Unlock()
	if r.URL.Path == "/login" {
		select {
		case loginSlots <- struct{}{}:
			defer func() { <-loginSlots }()
		default:
			fail(w, 429, "登录请求过多，请稍后再试")
			return
		}
		var data struct{ Email, Password string }
		if json.NewDecoder(r.Body).Decode(&data) != nil || !matches(data.Password, stored) || !strings.EqualFold(strings.TrimSpace(data.Email), email) {
			time.Sleep(time.Second)
			fail(w, 401, "邮箱或密码错误")
			return
		}
		mu.Lock()
		if stored != pass || email != adminEmail {
			mu.Unlock()
			fail(w, 401, "请重新登录")
			return
		}
		session = secret()
		until = time.Now().Add(12 * time.Hour)
		http.SetCookie(w, &http.Cookie{Name: "wbLite", Value: session, HttpOnly: true, SameSite: http.SameSiteStrictMode, Path: "/", MaxAge: 43200})
		mu.Unlock()
		event("管理员登录")
		reply(w, obj{})
		return
	}
	c, _ := r.Cookie("wbLite")
	mu.Lock()
	valid := c != nil && same(c.Value, session) && time.Now().Before(until)
	mu.Unlock()
	if !valid {
		fail(w, 401, "请登录")
		return
	}
	switch r.URL.Path {
	case "/models", "/model-test":
		ctx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
		defer cancel()
		modelAPI(w, r.WithContext(ctx), true)
		return
	case "/release", "/upgrade":
		releaseHandler(w, r)
		return
	case "/tunnel":
		tunnelHandler(w, r)
		return
	case "/requests":
		reply(w, recentRequests())
		return
	case "/email":
		var data struct{ Current, Email string }
		if json.NewDecoder(r.Body).Decode(&data) != nil || !matches(data.Current, stored) {
			time.Sleep(time.Second)
			fail(w, 403, "当前密码不正确")
			return
		}
		newEmail := strings.TrimSpace(data.Email)
		if addr, err := mail.ParseAddress(newEmail); err != nil || addr.Address != newEmail || len(newEmail) > 254 || strings.EqualFold(newEmail, email) {
			fail(w, 400, "请输入与当前账号不同的有效邮箱")
			return
		}
		mu.Lock()
		if session != c.Value || stored != pass || email != adminEmail || !time.Now().Before(until) {
			mu.Unlock()
			fail(w, 401, "请重新登录")
			return
		}
		err := os.WriteFile("admin-email.tmp", []byte(newEmail), 0600)
		if err == nil {
			err = os.Rename("admin-email.tmp", "admin-email")
		}
		if err != nil {
			mu.Unlock()
			fail(w, 500, "邮箱保存失败")
			return
		}
		adminEmail = newEmail
		session = ""
		mu.Unlock()
		event("管理员已修改登录邮箱")
	case "/password":
		var data struct{ Current, New string }
		if json.NewDecoder(r.Body).Decode(&data) != nil || !matches(data.Current, stored) {
			time.Sleep(time.Second)
			fail(w, 403, "当前密码不正确")
			return
		}
		if len([]rune(data.New)) < 7 || len(data.New) > 72 || same(data.Current, data.New) {
			fail(w, 400, "新密码至少 7 个字符，最多 72 字节，且须与当前密码不同")
			return
		}
		hash := passwordHash(data.New, nil)
		mu.Lock()
		if session != c.Value || stored != pass {
			mu.Unlock()
			fail(w, 401, "请重新登录")
			return
		}
		if err := savePassword(hash); err != nil {
			mu.Unlock()
			fail(w, 500, "密码保存失败")
			return
		}
		pass = hash
		session = ""
		mu.Unlock()
		event("管理员已修改登录密码")
	case "/logout":
		mu.Lock()
		session = ""
		mu.Unlock()
	case "/preferred":
		var data struct{ ID *string }
		if json.NewDecoder(r.Body).Decode(&data) != nil || data.ID == nil {
			fail(w, 400, "请选择账号")
			return
		}
		id := *data.ID
		mu.Lock()
		if id != "" && pool[id] == nil {
			mu.Unlock()
			fail(w, 400, "账号已不存在，请重新选择")
			return
		}
		err := savePreference(id)
		mu.Unlock()
		if err != nil {
			fail(w, 500, "无法保存优先账号")
			return
		}
		if id == "" {
			event("反代 API · 已恢复自动轮换")
		} else {
			event("反代 API · 已设置优先账号")
		}
	case "/status":
		mu.Lock()
		selected := preferred
		rows := []obj{}
		for id, a := range pool {
			rows = append(rows, obj{"id": id, "name": a.Nickname, "uid": a.UID, "day": stamp(a)})
		}
		logs := events
		mu.Unlock()
		reply(w, obj{"email": email, "preferred": selected, "rows": rows, "logs": logs, "today": time.Now().In(zone).Format("2006-01-02")})
		return
	case "/key":
		reply(w, obj{"key": key})
		return
	case "/start", "/poll":
		oauth(w, r, r.URL.Path == "/start")
		return
	case "/check":
		go check(true)
	case "/remove":
		id := r.URL.Query().Get("id")
		mu.Lock()
		a := pool[id]
		if a != nil {
			if preferred == id && savePreference("") != nil {
				mu.Unlock()
				fail(w, 500, "优先设置清除失败，未移除账号")
				return
			}
			delete(pool, id)
		}
		mu.Unlock()
		if a != nil {
			os.Remove(a.FilePath)
			os.Remove(a.FilePath + ".day")
			event("已移除账号")
		}
	default:
		http.NotFound(w, r)
		return
	}
	reply(w, obj{})
}
func main() {
	if len(os.Args) == 1 {
		launch()
		return
	}
	if os.Args[1] == "--version" {
		fmt.Println(version)
		return
	}
	if os.Args[1] != "--serve" {
		if dir := os.Getenv("WBLITE_LOGIN_DIR"); dir != "" {
			stateFile = filepath.Join(dir, "wb2api-login-state.json")
		}
		loginCLI()
		return
	}
	addr := os.Getenv("LISTEN")
	if addr == "" {
		addr = "127.0.0.1:7864"
	}
	dir, _ := os.Getwd()
	stateFile = filepath.Join(dir, "wb2api-login-state.json")
	if e := os.MkdirAll("accounts", 0700); e != nil {
		log.Fatal(e)
	}
	if !prepareSetup(addr) {
		cred := func(name, prefix string) string {
			b, e := os.ReadFile(name)
			if os.IsNotExist(e) {
				b = []byte(prefix + secret())
				e = os.WriteFile(name, b, 0600)
			}
			if e != nil || len(strings.TrimSpace(string(b))) < 20 {
				log.Fatal("invalid credentials")
			}
			return strings.TrimSpace(string(b))
		}
		emailBytes, readErr := os.ReadFile("admin-email")
		adminEmail = strings.TrimSpace(string(emailBytes))
		if addr, err := mail.ParseAddress(adminEmail); readErr != nil || err != nil || addr.Address != adminEmail {
			log.Fatal("invalid admin-email")
		}
		pass = loadPassword()
		key = cred("api-key", "sk-")
		loadRequests()
		b, _ := os.ReadFile("events.json")
		json.Unmarshal(b, &events)
		files, _ := filepath.Glob("accounts/*.json")
		for _, f := range files {
			b, _ := os.ReadFile(f)
			a, e := auth.Parse(b)
			if e == nil {
				a.FilePath = f
				pool[strings.TrimSuffix(filepath.Base(f), ".json")] = a
			} else {
				event("账号文件读取失败")
			}
		}
		if data, err := os.ReadFile("preferred"); err == nil && pool[string(data)] != nil {
			preferred = string(data)
		}
		loadTunnelConfig()
		event("服务已启动")
	}
	go func() {
		check(false)
		for t := range time.Tick(time.Minute) {
			t = t.In(zone)
			if t.Minute() == 0 && (t.Hour() == 9 || t.Hour() == 21) {
				check(false)
			}
		}
	}()
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatal(err)
	}
	confirmUpdate()
	setTunnelLocalAddr(listener.Addr().String())
	log.Printf("WorkBuddy API Lite %s  http://%s/", version, addr)
	server := &http.Server{Handler: http.HandlerFunc(serve), ReadHeaderTimeout: 8 * time.Second, IdleTimeout: 60 * time.Second, ReadTimeout: 90 * time.Second, WriteTimeout: 10 * time.Minute}
	go func() {
		<-restart
		stopTunnel()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		server.Shutdown(ctx)
		os.Exit(42)
	}()
	if err := server.Serve(listener); err != http.ErrServerClosed {
		log.Fatal(err)
	}
	select {}
}
