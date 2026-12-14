package sysprobe

import (
	"context"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

type systemProxyConfig struct {
	proxyURL *url.URL
	bypass   []string
}

var (
	sysProxyOnce sync.Once
	sysProxyCfg  systemProxyConfig
)

// ResolveHTTPProxy resolves the effective HTTP(S) proxy for outbound requests:
// 1. Honors standard environment variables (HTTPS_PROXY / HTTP_PROXY / NO_PROXY).
// 2. Always bypasses loopback hosts (127.0.0.1 / localhost / ::1).
// 3. Falls back to OS system proxy settings (Windows WinINET registry or macOS `scutil --proxy`).
func ResolveHTTPProxy(req *http.Request) (*url.URL, error) {
	if u, err := http.ProxyFromEnvironment(req); err == nil && u != nil {
		return u, nil
	}
	if req == nil || req.URL == nil {
		return nil, nil
	}
	host := strings.ToLower(req.URL.Hostname())
	if host == "" || host == "127.0.0.1" || host == "localhost" || host == "::1" {
		return nil, nil
	}
	if runtime.GOOS != "windows" && runtime.GOOS != "darwin" {
		return nil, nil
	}
	sysProxyOnce.Do(func() {
		switch runtime.GOOS {
		case "windows":
			sysProxyCfg = detectWindowsSystemProxy()
		case "darwin":
			sysProxyCfg = detectMacSystemProxy()
		}
	})
	if sysProxyCfg.proxyURL == nil {
		return nil, nil
	}
	if hostMatchesBypassList(host, sysProxyCfg.bypass) {
		return nil, nil
	}
	return sysProxyCfg.proxyURL, nil
}

func detectWindowsSystemProxy() systemProxyConfig {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "reg.exe", "query", `HKCU\Software\Microsoft\Windows\CurrentVersion\Internet Settings`)
	hideProxyCommandWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return systemProxyConfig{}
	}
	return parseWindowsProxyOutput(string(out))
}

func parseWindowsProxyOutput(txt string) systemProxyConfig {
	reEn := regexp.MustCompile(`(?m)^\s*ProxyEnable\s+REG_DWORD\s+0x([0-9a-fA-F]+)`)
	mEn := reEn.FindStringSubmatch(txt)
	if len(mEn) < 2 || strings.TrimLeft(mEn[1], "0") != "1" {
		return systemProxyConfig{}
	}
	reSrv := regexp.MustCompile(`(?m)^\s*ProxyServer\s+REG_SZ\s+(.+)$`)
	mSrv := reSrv.FindStringSubmatch(txt)
	if len(mSrv) < 2 {
		return systemProxyConfig{}
	}
	raw := strings.TrimSpace(mSrv[1])
	if strings.Contains(raw, "=") {
		picked := ""
		for _, seg := range strings.Split(raw, ";") {
			k, v, ok := strings.Cut(seg, "=")
			if !ok {
				continue
			}
			kl := strings.ToLower(strings.TrimSpace(k))
			if kl == "https" {
				picked = strings.TrimSpace(v)
				break
			}
			if kl == "http" && picked == "" {
				picked = strings.TrimSpace(v)
			}
		}
		raw = picked
	}
	u := parseNormalizedProxyURL(raw)
	if u == nil {
		return systemProxyConfig{}
	}
	var bypass []string
	reOv := regexp.MustCompile(`(?m)^\s*ProxyOverride\s+REG_SZ\s+(.+)$`)
	if mOv := reOv.FindStringSubmatch(txt); len(mOv) >= 2 {
		for _, item := range strings.Split(mOv[1], ";") {
			if rule := strings.TrimSpace(item); rule != "" {
				bypass = append(bypass, rule)
			}
		}
	}
	return systemProxyConfig{proxyURL: u, bypass: bypass}
}

func detectMacSystemProxy() systemProxyConfig {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "scutil", "--proxy")
	out, err := cmd.Output()
	if err != nil {
		return systemProxyConfig{}
	}
	return parseMacScutilProxyOutput(string(out))
}

func parseMacScutilProxyOutput(txt string) systemProxyConfig {
	kv := make(map[string]string)
	var bypass []string
	inExceptions := false
	for _, rawLine := range strings.Split(strings.ReplaceAll(txt, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if inExceptions {
			if line == "}" {
				inExceptions = false
				continue
			}
			if _, val, ok := strings.Cut(line, ":"); ok {
				if rule := strings.TrimSpace(val); rule != "" {
					bypass = append(bypass, rule)
				}
			}
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		if key == "ExceptionsList" && strings.Contains(val, "<array>") {
			inExceptions = true
			continue
		}
		kv[key] = val
	}

	var raw string
	if kv["HTTPSEnable"] == "1" && kv["HTTPSProxy"] != "" {
		raw = kv["HTTPSProxy"]
		if port := kv["HTTPSPort"]; port != "" && port != "0" {
			raw += ":" + port
		}
	} else if kv["HTTPEnable"] == "1" && kv["HTTPProxy"] != "" {
		raw = kv["HTTPProxy"]
		if port := kv["HTTPPort"]; port != "" && port != "0" {
			raw += ":" + port
		}
	}
	u := parseNormalizedProxyURL(raw)
	if u == nil {
		return systemProxyConfig{}
	}
	return systemProxyConfig{proxyURL: u, bypass: bypass}
}

func parseNormalizedProxyURL(raw string) *url.URL {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil
	}
	return u
}

func hostMatchesBypassList(host string, rules []string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	if h == "" || len(rules) == 0 {
		return false
	}
	for _, raw := range rules {
		r := strings.ToLower(strings.TrimSpace(raw))
		if r == "" {
			continue
		}
		if r == "*" {
			return true
		}
		if r == "<local>" {
			if !strings.Contains(h, ".") {
				return true
			}
			continue
		}
		if idx := strings.LastIndexByte(r, ':'); idx > 0 && !strings.Contains(r, "]") {
			r = r[:idx]
		}
		if strings.HasPrefix(r, "*.") {
			suf := r[1:] // ".local"
			if strings.HasSuffix(h, suf) || h == r[2:] {
				return true
			}
			continue
		}
		bare := strings.TrimPrefix(r, ".")
		if h == bare || strings.HasSuffix(h, "."+bare) {
			return true
		}
	}
	return false
}
