package main

import (
	"fmt"
	"github.com/wangshuyu/workbuddy2api-test/internal/upstream"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestLite(t *testing.T) {
	t.Chdir(t.TempDir())
	os.Mkdir("accounts", 0700)
	key = "local-test"
	for _, uid := range []string{"101", "102"} {
		if e := add([]byte(fmt.Sprintf(`{"uid":"%s","nickname":"u","access_token":"fake","refresh_token":"fake","expires_in":86400,"realm":"cn","domain":"copilot.tencent.com"}`, uid))); e != nil {
			t.Fatal(e)
		}
	}
	if len(snapshot()) != 2 {
		t.Fatal("pool")
	}
	var calls atomic.Int32
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			fmt.Fprint(w, `{"code":0,"data":{"models":[{"id":"fast-model","name":"快速","maxOutputTokens":4096},{"id":"balanced-model","name":"均衡","maxOutputTokens":4096},{"id":"deep-model","name":"极致","maxOutputTokens":4096},{"id":"test","name":"Test Model","vendor":"fixture","maxOutputTokens":4096}],"agents":[{"name":"cli","models":["fast-model","balanced-model","deep-model","test"]}]}}`)
			return
		}
		if calls.Add(1) == 3 {
			w.WriteHeader(403)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: "+`{"id":"chatcmpl-test","object":"chat.completion.chunk","model":"test","choices":[{"index":0,"delta":{"role":"assistant","content":"hello"},"finish_reason":null}]}`+"\n\ndata: "+`{"id":"chatcmpl-test","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
	}))
	defer mock.Close()
	up = &upstream.Client{ChatBaseCN: mock.URL, ChatHTTP: mock.Client(), HTTP: mock.Client()}
	for _, stream := range []bool{true, false} {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(fmt.Sprintf(`{"model":"test","messages":[{"role":"user","content":"private-message"}],"stream":%t}`, stream)))
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		serve(w, r)
		if w.Code != 200 || !strings.Contains(w.Body.String(), "hello") {
			t.Fatal(w.Code, w.Body.String(), events)
		}
	}
	w := httptest.NewRecorder()
	serve(w, httptest.NewRequest("GET", "/v1/models?token=private-query", nil))
	b, err := os.ReadFile("requests.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{key, "private-message", "private-query", "hello"} {
		if strings.Contains(string(b), v) {
			t.Fatal("sensitive log")
		}
	}
	entries = nil
	loadRequests()
	if len(entries) != 3 || entries[0].Status != 401 || entries[1].Mode != "普通" || entries[2].Mode != "流式" || entries[2].Status != 200 {
		t.Fatal(entries)
	}
	w = httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/requests", nil)
	req.Header.Set("X-Lite", "1")
	serve(w, req)
	if w.Code != 401 {
		t.Fatal("log access")
	}
	if next.Load() != 2 {
		t.Fatal("rotation")
	}
	session = "test-session"
	until = time.Now().Add(time.Hour)
	admin := func(path, body string) int {
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		req.Header.Set("X-Lite", "1")
		req.AddCookie(&http.Cookie{Name: "wbLite", Value: session})
		w := httptest.NewRecorder()
		serve(w, req)
		return w.Code
	}
	target := snapshot()[1]
	id := strings.TrimSuffix(filepath.Base(target.FilePath), ".json")
	if admin("/preferred", `{"id":"unknown"}`) != 400 || admin("/preferred", fmt.Sprintf(`{"id":"%s"}`, id)) != 200 {
		t.Fatal("select")
	}
	disk, _ := os.ReadFile("preferred")
	if string(disk) != id || routeAccounts()[0] != target || routeAccounts()[0] != target {
		t.Fatal("priority")
	}
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"test","messages":[{"role":"user","content":"test"}]}`))
	r.Header.Set("Authorization", "Bearer "+key)
	w = httptest.NewRecorder()
	serve(w, r)
	if w.Code != 200 || entries[0].Attempts != 2 || routeAccounts()[0] != target {
		t.Fatal("failover", w.Code, entries[0])
	}
	if admin("/remove?id="+id, "") != 200 || preferred != "" || len(routeAccounts()) != 1 {
		t.Fatal("remove")
	}
	for _, path := range []string{"/model-test", "/models"} {
		req := httptest.NewRequest("POST", path, nil)
		req.Header.Set("X-Lite", "1")
		w := httptest.NewRecorder()
		serve(w, req)
		if w.Code != 401 {
			t.Fatal("expected authenticated console", path, w.Code)
		}
	}
	if admin("/model-test", `{}`) != 400 || admin("/model-test", `{"model":"test"}`) != 200 || entries[0].Mode != "测试" || entries[0].Model != "test" {
		t.Fatal("model probe", entries[0])
	}
	req = httptest.NewRequest("POST", "/models", nil)
	req.Header.Set("X-Lite", "1")
	req.AddCookie(&http.Cookie{Name: "wbLite", Value: session})
	w = httptest.NewRecorder()
	serve(w, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"vendor":"fixture"`) || strings.Contains(w.Body.String(), key) {
		t.Fatal("model list", w.Code, w.Body.String())
	}
	for _, hidden := range []string{"fast-model", "balanced-model", "deep-model"} {
		if strings.Contains(w.Body.String(), hidden) {
			t.Fatal("unexpected preset model", hidden, w.Body.String())
		}
	}
}
