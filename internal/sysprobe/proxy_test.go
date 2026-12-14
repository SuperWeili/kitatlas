package sysprobe

import "testing"

func TestParseWindowsProxyOutput(t *testing.T) {
	sample := `
HKEY_CURRENT_USER\Software\Microsoft\Windows\CurrentVersion\Internet Settings
    ProxyEnable    REG_DWORD    0x1
    ProxyServer    REG_SZ    http=127.0.0.1:7890;https=127.0.0.1:7891
    ProxyOverride  REG_SZ    localhost;127.*;*.corp.local;<local>
`
	cfg := parseWindowsProxyOutput(sample)
	if cfg.proxyURL == nil || cfg.proxyURL.String() != "http://127.0.0.1:7891" {
		t.Fatalf("unexpected win proxy URL: %+v", cfg.proxyURL)
	}
	if !hostMatchesBypassList("intranet", cfg.bypass) {
		t.Fatalf("expected <local> to bypass bare hostname")
	}
	if !hostMatchesBypassList("git.corp.local", cfg.bypass) {
		t.Fatalf("expected *.corp.local to bypass")
	}
	if hostMatchesBypassList("api.github.com", cfg.bypass) {
		t.Fatalf("api.github.com must not be bypassed")
	}

	disabled := parseWindowsProxyOutput("    ProxyEnable    REG_DWORD    0x0\n    ProxyServer    REG_SZ    127.0.0.1:7890\n")
	if disabled.proxyURL != nil {
		t.Fatalf("expected nil proxy when ProxyEnable=0")
	}
}

func TestParseMacScutilProxyOutput(t *testing.T) {
	sample := `
<dictionary> {
  ExceptionsList : <array> {
    0 : 127.0.0.1
    1 : localhost
    2 : *.local
  }
  HTTPEnable : 1
  HTTPPort : 7890
  HTTPProxy : 127.0.0.1
  HTTPSEnable : 1
  HTTPSPort : 7891
  HTTPSProxy : 127.0.0.1
}
`
	cfg := parseMacScutilProxyOutput(sample)
	if cfg.proxyURL == nil || cfg.proxyURL.String() != "http://127.0.0.1:7891" {
		t.Fatalf("unexpected mac proxy URL: %+v", cfg.proxyURL)
	}
	if !hostMatchesBypassList("macbook.local", cfg.bypass) {
		t.Fatalf("expected *.local to match mac ExceptionsList")
	}
	if hostMatchesBypassList("api.github.com", cfg.bypass) {
		t.Fatalf("api.github.com must not match mac ExceptionsList")
	}

	httpFallback := parseMacScutilProxyOutput("<dictionary> {\n  HTTPEnable : 1\n  HTTPPort : 8080\n  HTTPProxy : 127.0.0.1\n}\n")
	if httpFallback.proxyURL == nil || httpFallback.proxyURL.String() != "http://127.0.0.1:8080" {
		t.Fatalf("expected HTTP proxy fallback on mac, got %+v", httpFallback.proxyURL)
	}
}
