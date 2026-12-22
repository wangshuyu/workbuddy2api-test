package main

import (
	"encoding/json"
	"log"
	"net"
	"net/http"
	"net/mail"
	"os"
	"strings"
	"sync"
	"sync/atomic"
)

var needsSetup atomic.Bool
var setupMu sync.Mutex
var setupCode string

func absent(name string) bool {
	_, err := os.Stat(name)
	return os.IsNotExist(err)
}

func prepareSetup(addr string) bool {
	if !absent("admin-email") || !absent("password") {
		return false
	}
	// Never allow a missing credential pair to expose existing user data.
	files, err := os.ReadDir("accounts")
	if err != nil || len(files) != 0 || !absent("api-key") || !absent("events.json") || !absent("requests.json") {
		log.Fatal("existing data without credentials: restore admin-email and password")
	}
	host, _, _ := net.SplitHostPort(addr)
	if !net.ParseIP(host).IsLoopback() && host != "localhost" {
		setupCode = secret()[:16]
		log.Print("首次初始化验证码 / Setup code: ", setupCode)
	}
	needsSetup.Store(true)
	return true
}

func setupHandler(w http.ResponseWriter, r *http.Request) {
	setupMu.Lock()
	defer setupMu.Unlock()
	if !needsSetup.Load() {
		fail(w, 409, "已完成初始化，请刷新页面")
		return
	}
	var data struct{ Email, Password, Confirm, Code string }
	if json.NewDecoder(r.Body).Decode(&data) != nil {
		fail(w, 400, "请输入邮箱和密码")
		return
	}
	if setupCode != "" && !same(data.Code, setupCode) {
		fail(w, 403, "请核对启动日志中的初始化验证码")
		return
	}
	if setupCode == "" {
		host, _, _ := net.SplitHostPort(r.Host)
		if host != "localhost" && !net.ParseIP(host).IsLoopback() {
			fail(w, 403, "请从本机访问初始化页面")
			return
		}
	}
	addr := strings.TrimSpace(data.Email)
	if a, e := mail.ParseAddress(addr); e != nil || a.Address != addr || len(addr) > 254 {
		fail(w, 400, "邮箱格式不正确")
		return
	}
	if data.Password != data.Confirm || len([]rune(data.Password)) < 7 || len(data.Password) > 72 {
		fail(w, 400, "两次密码须一致，至少 7 个字符，最多 72 字节")
		return
	}
	hash, k := passwordHash(data.Password, nil), "sk-"+secret()
	created := []string{}
	for _, item := range []struct{ name, value string }{{"admin-email", addr}, {"password", hash}, {"api-key", k}} {
		f, err := os.OpenFile(item.name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err == nil {
			created = append(created, item.name)
			_, err = f.WriteString(item.value)
			if e := f.Close(); err == nil {
				err = e
			}
		}
		if err != nil {
			for _, name := range created {
				os.Remove(name)
			}
			fail(w, 500, "保存失败，请检查数据目录权限")
			return
		}
	}
	mu.Lock()
	adminEmail, pass, key = addr, hash, k
	mu.Unlock()
	needsSetup.Store(false)
	event("初始化完成")
	reply(w, obj{"ok": true})
}
