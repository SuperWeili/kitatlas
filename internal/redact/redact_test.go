package redact

import (
	"reflect"
	"testing"

	"github.com/SuperWeili/kitatlas/internal/model"
)

func TestScrubTextBuiltins(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "empty",
			in:   "",
			want: "",
		},
		{
			name: "clean text untouched",
			in:   "Set JAVA_HOME and run D:\\jdk17\\jdk-17.0.12\\bin\\java.exe -version",
			want: "Set JAVA_HOME and run D:\\jdk17\\jdk-17.0.12\\bin\\java.exe -version",
		},
		{
			name: "openai and anthropic keys",
			in:   "key sk-proj-abc1234567890XYZ and sk-ant-0987654321ABCDEF",
			want: "key <REDACTED> and <REDACTED>",
		},
		{
			name: "github tokens",
			in:   "ghp_1234567890abcdef1234567890abcdef and github_pat_11AA22BB33CC44DD55EE66FF",
			want: "<REDACTED> and <REDACTED>",
		},
		{
			name: "google aws slack jwt",
			in:   "AIzaSyD-1234567890abcdef12345 AKIAIOSFODNN7EXAMPLE xoxb-123456-abcdef eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.dozjgNryP4J3jVmNHl0w5N_XgL0n3I9PlFUP0THsR8U",
			want: "<REDACTED> <REDACTED> <REDACTED> <REDACTED>",
		},
		{
			name: "url basic auth",
			in:   "postgres://admin:superSecret99@localhost:5432/app",
			want: "postgres://admin:<REDACTED>@localhost:5432/app",
		},
		{
			name: "bearer and x-api-key headers",
			in:   "Authorization: Bearer abcdef1234567890xyz== x-api-key: superSecretHeaderKey99",
			want: "Authorization: Bearer <REDACTED> x-api-key: <REDACTED>",
		},
		{
			name: "hyphenated prose not mangled",
			in:   "KitAtlas low-token tool lookup and Zero-Secret policy",
			want: "KitAtlas low-token tool lookup and Zero-Secret policy",
		},
		{
			name: "cli flags with equals and space",
			in:   "tool --api-key=secret_val_123 --token myTokenValue99 --password 'p@ss word'",
			want: "tool --api-key=<REDACTED> --token <REDACTED> --password <REDACTED>",
		},
		{
			name: "inline env assignments",
			in:   "OPENAI_API_KEY=my_raw_secret DB_PASSWORD=hunter2 ./run.sh",
			want: "OPENAI_API_KEY=<REDACTED> DB_PASSWORD=<REDACTED> ./run.sh",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ScrubText(tc.in, nil)
			if got != tc.want {
				t.Fatalf("ScrubText(%q)\n got: %q\nwant: %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestCompileExtraAndScrubArgs(t *testing.T) {
	extra, err := CompileExtra([]string{"", "CUSTOM_[0-9]{6}"})
	if err != nil {
		t.Fatalf("CompileExtra unexpected error: %v", err)
	}
	if got := ScrubText("id CUSTOM_123456 ok", extra); got != "id <REDACTED> ok" {
		t.Fatalf("unexpected custom redaction: %q", got)
	}

	if _, err := CompileExtra([]string{"[invalid"}); err == nil {
		t.Fatalf("expected error on invalid regex")
	}
	if empty, err := CompileExtra(nil); err != nil || empty != nil {
		t.Fatalf("expected nil for empty patterns, got %v, %v", empty, err)
	}

	if got := ScrubArgs(nil, extra); got != nil {
		t.Fatalf("expected nil args")
	}
	args := ScrubArgs([]string{"-y", "mcp-foo", "--api-key", "opaque_secret_12345", "--token=abc12345", "CUSTOM_999999"}, extra)
	want := []string{"-y", "mcp-foo", "--api-key", "<REDACTED>", "--token=<REDACTED>", "<REDACTED>"}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("ScrubArgs got %v, want %v", args, want)
	}
}

func TestEnvKeysExtraction(t *testing.T) {
	if EnvKeysOnly(nil) != nil {
		t.Fatal("expected nil for empty map")
	}
	got := EnvKeysOnly(map[string]string{"Z_KEY": "secret1", "A_KEY": "secret2", " ": "skip"})
	want := []string{"A_KEY", "Z_KEY"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("EnvKeysOnly got %v, want %v", got, want)
	}

	if EnvKeysFromAny(nil) != nil {
		t.Fatal("expected nil for empty any map")
	}
	gotAny := EnvKeysFromAny(map[string]any{"B": 1, "A": "secret", "": "ignore"})
	wantAny := []string{"A", "B"}
	if !reflect.DeepEqual(gotAny, wantAny) {
		t.Fatalf("EnvKeysFromAny got %v, want %v", gotAny, wantAny)
	}
}

func TestSanitizeAssetAndHasSuspiciousSecret(t *testing.T) {
	SanitizeAsset(nil, nil) // no-op safety

	a := &model.Asset{
		Name:        "Tool sk-proj-nameleak12345678",
		Path:        "https://user:pass123@example.com/mcp",
		InstallRoot: "D:\\Tools\\demo --token=rootsecret999",
		InstallCmd:  "winget install Demo --api-key=cmdsecret12345",
		Summary:     "uses sk-proj-1234567890abcdef",
		Usage:       "cli --token=mysecretvalue123",
		Uninstall:   "rm -rf /opt/tool # token ghp_1234567890abcdef1234567890abcdef",
		Notes:       "DB_PASSWORD=topsecretvalue",
		Tags:        []string{"clean", "x-api-key=secretTagVal99"},
		Endpoints:   []string{"http://admin:pwd999@127.0.0.1:8080"},
		EnvKeys:     []string{"OPENAI_API_KEY=leaked_value", "JAVA_HOME", "JAVA_HOME", " =bad"},
	}
	SanitizeAsset(a, nil)

	if a.Name != "Tool <REDACTED>" {
		t.Fatalf("unsanitized name: %q", a.Name)
	}
	if a.Tags[1] != "x-api-key: <REDACTED>" {
		t.Fatalf("unsanitized tag: %q", a.Tags[1])
	}

	if a.Path != "https://user:<REDACTED>@example.com/mcp" {
		t.Fatalf("unsanitized path: %q", a.Path)
	}
	if a.InstallRoot != "D:\\Tools\\demo --token=<REDACTED>" {
		t.Fatalf("unsanitized install_root: %q", a.InstallRoot)
	}
	if a.InstallCmd != "winget install Demo --api-key=<REDACTED>" {
		t.Fatalf("unsanitized install_cmd: %q", a.InstallCmd)
	}
	if a.Summary != "uses <REDACTED>" {
		t.Fatalf("unsanitized summary: %q", a.Summary)
	}
	if a.Usage != "cli --token=<REDACTED>" {
		t.Fatalf("unsanitized usage: %q", a.Usage)
	}
	if a.Uninstall != "rm -rf /opt/tool # token <REDACTED>" {
		t.Fatalf("unsanitized uninstall: %q", a.Uninstall)
	}
	if a.Notes != "DB_PASSWORD=<REDACTED>" {
		t.Fatalf("unsanitized notes: %q", a.Notes)
	}
	if a.Endpoints[0] != "http://admin:<REDACTED>@127.0.0.1:8080" {
		t.Fatalf("unsanitized endpoint: %q", a.Endpoints[0])
	}
	wantEnv := []string{"JAVA_HOME", "OPENAI_API_KEY"}
	if !reflect.DeepEqual(a.EnvKeys, wantEnv) {
		t.Fatalf("EnvKeys got %v, want %v", a.EnvKeys, wantEnv)
	}

	if HasSuspiciousSecret("") {
		t.Fatal("empty string should not be suspicious")
	}
	if HasSuspiciousSecret("normal string") {
		t.Fatal("clean string should not be suspicious")
	}
	if !HasSuspiciousSecret("token ghp_1234567890abcdef12345678") {
		t.Fatal("expected secret detection")
	}
}
