package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

var version = "v1.0.0"

const repo = "wangshuyu/workbuddy2api-test"

var stable = regexp.MustCompile("^v(0|[1-9][0-9]{0,7})[.](0|[1-9][0-9]{0,7})[.](0|[1-9][0-9]{0,7})$")
var restart = make(chan struct{}, 1)
var updating sync.Mutex
var releaseClient = &http.Client{Timeout: 100 * time.Second, CheckRedirect: func(r *http.Request, via []*http.Request) error {
	host := r.URL.Hostname()
	if len(via) > 6 || r.URL.Scheme != "https" || (host != "github.com" && !strings.HasSuffix(host, ".githubusercontent.com")) {
		return errors.New("unexpected asset address")
	}
	return nil
}}

func newer(a, b string) bool {
	if !stable.MatchString(a) || !stable.MatchString(b) {
		return false
	}
	x, y := strings.Split(a[1:], "."), strings.Split(b[1:], ".")
	for i := range x {
		m, _ := strconv.Atoi(x[i])
		n, _ := strconv.Atoi(y[i])
		if m != n {
			return m > n
		}
	}
	return false
}
func platform() string { return runtime.GOOS + "-" + runtime.GOARCH }
func binaryName() string {
	if runtime.GOOS == "windows" {
		return "wblite.exe"
	}
	return "wblite"
}

type releaseInfo struct {
	Tag    string `json:"tag_name"`
	Body   string `json:"body"`
	Assets []struct{ Name, Digest string }
}

func download(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "WorkBuddy-API-Lite/"+version)
	res, err := releaseClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("GitHub HTTP %d", res.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || int64(len(b)) > limit {
		return nil, errors.New("invalid download")
	}
	return b, nil
}
func unpack(b []byte, digest string) ([]byte, error) {
	if fmt.Sprintf("sha256:%x", sha256.Sum256(b)) != digest {
		return nil, errors.New("SHA-256 校验失败")
	}
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return nil, err
	}
	for _, f := range z.File {
		if f.Name != binaryName() || !f.Mode().IsRegular() || f.UncompressedSize64 > 96<<20 {
			continue
		}
		r, err := f.Open()
		if err != nil {
			return nil, err
		}
		defer r.Close()
		out, e := io.ReadAll(io.LimitReader(r, 96<<20+1))
		if e != nil || len(out) == 0 || uint64(len(out)) != f.UncompressedSize64 {
			return nil, errors.New("invalid executable")
		}
		return out, nil
	}
	return nil, errors.New("missing executable")
}
func releaseHandler(w http.ResponseWriter, r *http.Request) {
	install := r.URL.Path == "/upgrade"
	var request struct{ Tag string }
	if install {
		if json.NewDecoder(r.Body).Decode(&request) != nil || !newer(request.Tag, version) {
			fail(w, 400, "版本无效，请重新检查更新")
			return
		}
		if !updating.TryLock() {
			fail(w, 409, "正在升级")
			return
		}
		defer updating.Unlock()
	}
	raw, err := download(r.Context(), "https://api.github.com/repos/"+repo+"/releases/latest", 2<<20)
	var info releaseInfo
	if err != nil || json.Unmarshal(raw, &info) != nil || !stable.MatchString(info.Tag) {
		fail(w, 502, "无法获取 GitHub 最新版本，请稍后重试")
		return
	}
	asset := "wblite-" + platform() + ".zip"
	var digest string
	for _, a := range info.Assets {
		if a.Name == asset {
			digest = a.Digest
		}
	}
	if !install {
		reply(w, obj{"version": version, "latest": info.Tag, "notes": info.Body, "available": newer(info.Tag, version), "supported": len(digest) == 71})
		return
	}
	if info.Tag != request.Tag || len(digest) != 71 || !absent(".updates/pending") {
		fail(w, 409, "发布包不可用或版本已变更，请重新检查")
		return
	}
	b, err := download(r.Context(), "https://github.com/"+repo+"/releases/download/"+info.Tag+"/"+asset, 64<<20)
	if err != nil {
		fail(w, 502, "下载失败，当前版本未变更")
		return
	}
	exe, err := unpack(b, digest)
	if err != nil {
		fail(w, 502, "安装包校验失败，当前版本未变更")
		return
	}
	if err = stageUpdate(info.Tag, exe); err != nil {
		log.Print(err)
		fail(w, 500, "预检失败，当前版本未变更")
		return
	}
	event("准备更新至 " + info.Tag)
	reply(w, obj{"ok": true})
	restart <- struct{}{}
}

func imagePath(tag string) string {
	return filepath.Join(".updates", tag+"-"+platform()+"-"+binaryName())
}
func stageUpdate(tag string, b []byte) error {
	if err := os.MkdirAll(".updates", 0700); err != nil {
		return err
	}
	path := imagePath(tag)
	if err := os.WriteFile(path+".tmp", b, 0700); err != nil {
		return err
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, path, "--version").Output()
	if err != nil || strings.TrimSpace(string(out)) != tag {
		return errors.New("version check failed")
	}
	if err := os.WriteFile(".updates/staging", []byte(tag), 0600); err != nil {
		return err
	}
	return os.Rename(".updates/staging", ".updates/pending")
}
func marker(name string) string {
	b, _ := os.ReadFile(".updates/" + name)
	if stable.Match(b) {
		return string(b)
	}
	return ""
}
func confirmUpdate() {
	if marker("pending") == version {
		if err := os.Rename(".updates/pending", ".updates/current"); err != nil {
			log.Fatal(err)
		}
		event("已更新至 " + version)
	}
}

// The launcher stays outside the data volume. Promote a staged version only
// after it has loaded the existing data and obtained the listening socket.
func launch() {
	exe, err := os.Executable()
	if err != nil {
		log.Fatal(err)
	}
	dir := os.Getenv("DATA_DIR")
	if dir == "" && absent("admin-email") && absent("password") && absent("api-key") && absent("accounts") {
		dir = filepath.Join(filepath.Dir(exe), "data")
	}
	if dir != "" {
		if err = os.MkdirAll(dir, 0700); err != nil {
			log.Fatal(err)
		}
		if err = os.Chdir(dir); err != nil {
			log.Fatal(err)
		}
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	for {
		chosen, tag := exe, version
		for _, name := range []string{"current", "pending"} {
			if v := marker(name); newer(v, tag) && !absent(imagePath(v)) {
				chosen, tag = imagePath(v), v
			}
		}
		cmd := exec.Command(chosen, "--serve")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		done := make(chan error, 1)
		if e := cmd.Start(); e != nil {
			done <- e
		} else {
			go func() { done <- cmd.Wait() }()
		}
		select {
		case <-signals:
			if cmd.Process != nil {
				cmd.Process.Kill()
			}
			<-done
			return
		case err = <-done:
		}
		if err == nil {
			return
		}
		if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() == 42 {
			continue
		}
		if marker("pending") == tag && chosen != exe {
			if e := os.Remove(".updates/pending"); e != nil {
				log.Fatal(e)
			}
			log.Print("升级启动失败，正在回退")
			continue
		}
		log.Fatal(err)
	}
}
