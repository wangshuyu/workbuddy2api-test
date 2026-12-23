package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

type tunnelConfig struct {
	Enabled bool   `json:"enabled"`
	Token   string `json:"token,omitempty"`
	Domain  string `json:"domain,omitempty"`
}

var (
	tunnelMu      sync.Mutex
	tunnelCfg     tunnelConfig
	tunnelState   = "stopped" // stopped | downloading | starting | running | error
	tunnelURL     string
	tunnelErr     string
	tunnelLocal   = "http://127.0.0.1:7864"
	tunnelCmd     *exec.Cmd
	tunnelCancel  context.CancelFunc
	tunnelGen     uint64
	quickURLRegex = regexp.MustCompile(`https://[a-z0-9-]+\.trycloudflare\.com`)
	cfClient      = &http.Client{Timeout: 180 * time.Second}
)

func loadTunnelConfig() {
	b, err := os.ReadFile("tunnel.json")
	if err != nil {
		return
	}
	var cfg tunnelConfig
	if json.Unmarshal(b, &cfg) != nil {
		return
	}
	tunnelMu.Lock()
	tunnelCfg = cfg
	tunnelMu.Unlock()
}

func saveTunnelConfig(cfg tunnelConfig) error {
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile("tunnel.json.tmp", b, 0600); err != nil {
		return err
	}
	return os.Rename("tunnel.json.tmp", "tunnel.json")
}

func setTunnelLocalAddr(addr string) {
	port := "7864"
	if i := strings.LastIndex(addr, ":"); i >= 0 && i+1 < len(addr) {
		port = addr[i+1:]
	}
	tunnelMu.Lock()
	tunnelLocal = "http://127.0.0.1:" + port
	autoStart := tunnelCfg.Enabled
	tunnelMu.Unlock()
	if autoStart {
		startTunnelAsync()
	}
}

func tunnelSnapshot() obj {
	tunnelMu.Lock()
	defer tunnelMu.Unlock()
	mode := "quick"
	if tunnelCfg.Token != "" {
		mode = "token"
	}
	publicURL := tunnelURL
	if mode == "token" && tunnelCfg.Domain != "" {
		publicURL = strings.TrimRight(tunnelCfg.Domain, "/")
	}
	return obj{
		"enabled":  tunnelCfg.Enabled,
		"state":    tunnelState,
		"mode":     mode,
		"url":      publicURL,
		"domain":   tunnelCfg.Domain,
		"hasToken": tunnelCfg.Token != "",
		"error":    tunnelErr,
		"localUrl": tunnelLocal,
	}
}

func stopTunnel() {
	tunnelMu.Lock()
	tunnelGen++
	cancel := tunnelCancel
	cmd := tunnelCmd
	tunnelCancel = nil
	tunnelCmd = nil
	tunnelState = "stopped"
	tunnelURL = ""
	tunnelErr = ""
	tunnelMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}

func startTunnelAsync() {
	tunnelMu.Lock()
	tunnelGen++
	gen := tunnelGen
	prevCancel := tunnelCancel
	prevCmd := tunnelCmd
	tunnelCancel = nil
	tunnelCmd = nil
	cfg := tunnelCfg
	localURL := tunnelLocal
	tunnelState = "starting"
	tunnelURL = ""
	tunnelErr = ""
	ctx, cancel := context.WithCancel(context.Background())
	tunnelCancel = cancel
	tunnelMu.Unlock()

	if prevCancel != nil {
		prevCancel()
	}
	if prevCmd != nil && prevCmd.Process != nil {
		_ = prevCmd.Process.Kill()
	}

	go runTunnel(ctx, gen, cfg, localURL)
}

func runTunnel(ctx context.Context, gen uint64, cfg tunnelConfig, localURL string) {
	bin, err := ensureCloudflared(ctx, gen)
	if err != nil {
		setTunnelError(gen, err.Error())
		return
	}

	args := []string{"tunnel", "--no-autoupdate"}
	if cfg.Token != "" {
		args = append(args, "run")
	} else {
		args = append(args, "--url", localURL)
	}

	cmd := exec.CommandContext(ctx, bin, args...)
	env := append([]string{}, os.Environ()...)
	if wd, err := os.Getwd(); err == nil {
		env = append(env, "HOME="+wd)
	}
	if cfg.Token != "" {
		env = append(env, "TUNNEL_TOKEN="+cfg.Token)
	}
	cmd.Env = env
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw

	tunnelMu.Lock()
	if tunnelGen != gen {
		tunnelMu.Unlock()
		_ = pr.Close()
		_ = pw.Close()
		return
	}
	tunnelCmd = cmd
	tunnelState = "starting"
	tunnelMu.Unlock()

	if err := cmd.Start(); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		setTunnelError(gen, "启动 cloudflared 失败："+err.Error())
		return
	}

	var lastLine string
	var lineMu sync.Mutex
	go func() {
		scanner := bufio.NewScanner(pr)
		scanner.Buffer(make([]byte, 0, 16*1024), 64*1024)
		for scanner.Scan() {
			line := scanner.Text()
			if strings.TrimSpace(line) != "" {
				lineMu.Lock()
				lastLine = line
				lineMu.Unlock()
			}
			parseTunnelLogLine(gen, cfg.Token != "", line)
		}
	}()

	err = cmd.Wait()
	_ = pw.Close()
	_ = pr.Close()

	tunnelMu.Lock()
	defer tunnelMu.Unlock()
	if tunnelGen != gen {
		return
	}
	tunnelCmd = nil
	if ctx.Err() != nil || !tunnelCfg.Enabled {
		tunnelState = "stopped"
		return
	}
	tunnelState = "error"
	lineMu.Lock()
	tail := lastLine
	lineMu.Unlock()
	if err != nil {
		tunnelErr = "cloudflared 已退出：" + err.Error()
	} else {
		tunnelErr = "cloudflared 已退出"
	}
	if tail != "" {
		tunnelErr += " | " + tail
	}
	log.Printf("Cloudflare Tunnel: %s", tunnelErr)
}

func parseTunnelLogLine(gen uint64, isToken bool, line string) {
	if !isToken {
		if m := quickURLRegex.FindString(line); m != "" {
			tunnelMu.Lock()
			wasRunning := tunnelState == "running" && tunnelURL == m
			if tunnelGen == gen {
				tunnelURL = m
				tunnelState = "running"
				tunnelErr = ""
			}
			tunnelMu.Unlock()
			if !wasRunning {
				log.Printf("Cloudflare Quick Tunnel: %s", m)
				event("公网穿透已连接（临时公网） " + m)
			}
			return
		}
	}
	if strings.Contains(line, "Registered tunnel connection") {
		tunnelMu.Lock()
		wasRunning := tunnelState == "running"
		if tunnelGen == gen {
			tunnelState = "running"
			tunnelErr = ""
		}
		tunnelMu.Unlock()
		if !wasRunning && isToken {
			event("公网穿透已连接（固定域名）")
		}
	}
}

func setTunnelError(gen uint64, msg string) {
	tunnelMu.Lock()
	defer tunnelMu.Unlock()
	if tunnelGen != gen {
		return
	}
	tunnelState = "error"
	tunnelErr = msg
	log.Printf("Cloudflare Tunnel: %s", msg)
}

func cloudflaredBinName() string {
	if runtime.GOOS == "windows" {
		return "cloudflared.exe"
	}
	return "cloudflared"
}

func cloudflaredAssetName() (string, bool, error) {
	switch runtime.GOOS + "/" + runtime.GOARCH {
	case "linux/amd64":
		return "cloudflared-linux-amd64", false, nil
	case "linux/arm64":
		return "cloudflared-linux-arm64", false, nil
	case "windows/amd64":
		return "cloudflared-windows-amd64.exe", false, nil
	case "darwin/amd64":
		return "cloudflared-darwin-amd64.tgz", true, nil
	case "darwin/arm64":
		return "cloudflared-darwin-arm64.tgz", true, nil
	default:
		return "", false, fmt.Errorf("当前平台（%s/%s）暂不支持自动下载 cloudflared", runtime.GOOS, runtime.GOARCH)
	}
}

func ensureCloudflared(ctx context.Context, gen uint64) (string, error) {
	if p := strings.TrimSpace(os.Getenv("CLOUDFLARED_PATH")); p != "" {
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	for _, candidate := range []string{"/usr/local/bin/cloudflared", "/cloudflared"} {
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
	}
	if p, err := exec.LookPath(cloudflaredBinName()); err == nil {
		return p, nil
	}
	localBin := filepath.Join(".bin", cloudflaredBinName())
	if abs, err := filepath.Abs(localBin); err == nil {
		localBin = abs
	}
	if info, err := os.Stat(localBin); err == nil && info.Size() > 1<<20 {
		return localBin, nil
	}

	asset, isTgz, err := cloudflaredAssetName()
	if err != nil {
		return "", err
	}

	tunnelMu.Lock()
	if tunnelGen == gen {
		tunnelState = "downloading"
		tunnelErr = ""
	}
	tunnelMu.Unlock()

	downloadURL := strings.TrimSpace(os.Getenv("CLOUDFLARED_DOWNLOAD_URL"))
	if downloadURL == "" {
		downloadURL = "https://github.com/cloudflare/cloudflared/releases/latest/download/" + asset
	}
	req, err := http.NewRequestWithContext(ctx, "GET", downloadURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "WorkBuddy-API-Lite/"+version)
	res, err := cfClient.Do(req)
	if err != nil {
		return "", errors.New("下载 cloudflared 失败，请检查网络或手动安装 cloudflared")
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return "", fmt.Errorf("下载 cloudflared 失败（HTTP %d）", res.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, 96<<20+1))
	if err != nil || len(data) == 0 || len(data) > 96<<20 {
		return "", errors.New("cloudflared 文件下载不完整")
	}
	if isTgz {
		data, err = extractTgzBinary(data, "cloudflared")
		if err != nil {
			return "", err
		}
	}
	if err := os.MkdirAll(".bin", 0700); err != nil {
		return "", err
	}
	tmp := localBin + ".tmp"
	if err := os.WriteFile(tmp, data, 0700); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, localBin); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return localBin, nil
}

func extractTgzBinary(tgz []byte, name string) ([]byte, error) {
	gr, err := gzip.NewReader(bytes.NewReader(tgz))
	if err != nil {
		return nil, err
	}
	defer gr.Close()
	tr := tar.NewReader(gr)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if filepath.Base(hdr.Name) == name && hdr.Typeflag == tar.TypeReg {
			return io.ReadAll(io.LimitReader(tr, 96<<20))
		}
	}
	return nil, errors.New("压缩包中缺少 cloudflared 可执行文件")
}

func normalizeDomain(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.HasPrefix(s, "http://") && !strings.HasPrefix(s, "https://") {
		s = "https://" + s
	}
	return strings.TrimRight(s, "/")
}

func tunnelHandler(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 16<<10))
	if len(bytes.TrimSpace(body)) == 0 {
		reply(w, tunnelSnapshot())
		return
	}
	var req struct {
		Enabled    *bool   `json:"enabled"`
		Token      *string `json:"token"`
		Domain     *string `json:"domain"`
		ClearToken bool    `json:"clearToken"`
	}
	if json.Unmarshal(body, &req) != nil {
		fail(w, 400, "请求参数无效")
		return
	}

	tunnelMu.Lock()
	next := tunnelCfg
	if req.Enabled != nil {
		next.Enabled = *req.Enabled
	}
	if req.ClearToken {
		next.Token = ""
	} else if req.Token != nil {
		t := strings.TrimSpace(*req.Token)
		if t != "" {
			next.Token = t
		}
	}
	if req.Domain != nil {
		next.Domain = normalizeDomain(*req.Domain)
	}
	if err := saveTunnelConfig(next); err != nil {
		tunnelMu.Unlock()
		fail(w, 500, "保存公网穿透配置失败")
		return
	}
	changed := next.Enabled != tunnelCfg.Enabled || next.Token != tunnelCfg.Token
	needStart := next.Enabled && (changed || tunnelState == "stopped" || tunnelState == "error")
	tunnelCfg = next
	tunnelMu.Unlock()

	if !next.Enabled {
		stopTunnel()
		event("已关闭公网穿透")
	} else if needStart {
		startTunnelAsync()
		if next.Token != "" {
			event("正在启动公网穿透（固定域名）")
		} else {
			event("正在启动公网穿透（临时公网）")
		}
	}
	reply(w, tunnelSnapshot())
}
