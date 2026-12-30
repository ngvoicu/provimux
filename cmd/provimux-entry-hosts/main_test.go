package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const fixture = "testdata/meta.json"
const version = "0000000000000001"

func read(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestGenerateAndCheck(t *testing.T) {
	root := t.TempDir()
	meta, pin, out := filepath.Join(root, "meta.json"), filepath.Join(root, "manifest.json"), filepath.Join(root, "out.go")
	raw := read(t, fixture)
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	write(t, meta, string(raw))
	write(t, pin, fmt.Sprintf(`{"dataset_version":%q,"sha256":%q}`, version, digest))
	args := []string{"-meta", meta, "-manifest", pin, "-out", out}
	check := append(args, "-check")
	if err := run(check); err == nil || !strings.Contains(err.Error(), "added api.together.xyz") {
		t.Fatalf("missing output: %v", err)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("check created output")
	}
	if err := run(append(args, "-dataset", version, "-sha256", digest)); err != nil {
		t.Fatal(err)
	}
	want := read(t, "../../"+prefix+"gen.go")
	for _, command := range [][]string{check, args, check} {
		if err := run(command); err != nil || !bytes.Equal(read(t, out), want) {
			t.Fatalf("expected reproducible committed bytes: %v", err)
		}
	}
	stale := strings.Replace(string(want), "cerebras.ai", "gone.ai", 1)
	stale = strings.Replace(stale, `"deepseek"`, `"wrong"`, 1)
	write(t, out, stale)
	const diff = "generated file differs\nadded api.cerebras.ai -> cerebras\nreassigned api.deepseek.com: wrong -> deepseek\ndeleted api.gone.ai -> cerebras"
	if err := run(check); err == nil || err.Error() != diff {
		t.Fatalf("drift: %v", err)
	}
	for _, invalid := range [][]string{
		{"-dataset", "ffffffffffffffff"}, {"-sha256", strings.Repeat("0", 64)},
		{"-meta", "https://providers.dev/api/v3/meta"}, {"-manifest", "file:///tmp/manifest"},
		{"-meta", root}, {"-meta", "-"}, {"positional"}, {"-out", meta}, {"-out", pin},
	} {
		if err := run(append(args, invalid...)); err == nil {
			t.Errorf("accepted %v", invalid)
		}
	}
	write(t, meta, string(raw)+" ")
	if err := run(args); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("raw input drift: %v", err)
	}
	write(t, meta, string(raw))
	for _, broken := range []string{
		`{}`, `null`, `{"dataset_version":"bad","sha256":"bad"}`,
		fmt.Sprintf(`{"dataset_version":%q,"sha256":"bad","sha256":%q}`, version, digest),
	} {
		write(t, pin, broken)
		if err := run(args); err == nil {
			t.Errorf("accepted manifest %s", broken)
		}
	}
	if string(read(t, out)) != stale {
		t.Fatal("check or failed validation changed output")
	}
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 3 {
		t.Fatalf("unexpected files: %v, %v", entries, err)
	}
}

func TestInvalidMetadata(t *testing.T) {
	const header = `{"id":"a","access":"api","api_key_hosts":["a.ai","b.ai"]}`
	const valid = `{"contract_version":3,"dataset_version":"0000000000000001","directory":{"providers":["a","b"]},"providers":[` + header + `]}`
	for _, raw := range []string{valid, `{"extension":{"ID":null,"Access":"future"},` + valid[1:]} {
		if _, err := parseHosts([]byte(raw), version); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ from, to string }{
		{valid, ""}, {valid, "null"}, {valid, valid + "{}"}, {valid, "[]"},
		{`"contract_version":3`, ""}, {":3", ":2"}, {":3", `:"3"`}, {version, "ffffffffffffffff"},
		{`"directory"`, `"undeclared"`}, {`["a","b"]`, "null"}, {`["a","b"]`, "[]"},
		{`["a","b"]`, `["b","a"]`}, {`["a","b"]`, `["a","a"]`}, {`["a","b"]`, `["b"]`},
		{`["a","b"]`, `[null]`}, {`["a","b"]`, `["a","a/b"]`}, {`["a","b"]`, `["a","zÜ"]`},
		{header, ""}, {header, "null"}, {header, header + "," + header},
		{header, header + `,{"id":"b","access":"api","api_key_hosts":["a.ai"]}`},
		{`"id":"a"`, `"id":null`}, {`"id":"a"`, `"id":"z"`}, {`"access"`, `"other"`},
		{`"api"`, "null"}, {`"api"`, `"unknown"`}, {`"api"`, `"subscription"`}, {`"api"`, "false"},
		{`"api_key_hosts"`, `"other"`}, {header, header + `,{"id":"b","access":"api","api_key_hosts":null}`}, {`"api_key_hosts"`, `"API_KEY_HOSTS"`},
		{`["a.ai","b.ai"]`, "[]"}, {`["a.ai","b.ai"]`, "null"}, {`["a.ai","b.ai"]`, `"a.ai"`},
		{`"b.ai"`, "null"}, {`"b.ai"`, "5"}, {`"b.ai"`, `"a.ai"`}, {`"b.ai"`, `"0.ai"`},
	} {
		raw := strings.Replace(valid, tc.from, tc.to, 1)
		if _, err := parseHosts([]byte(raw), version); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	for _, key := range []string{`"contract_version"`, `"providers"`, `"id"`, `"api_key_hosts"`} {
		dup := strings.Replace(valid, key, key+`:null,`+strings.Replace(key, "i", `\u0069`, 1), 1)
		if _, err := parseHosts([]byte(dup), version); err == nil || !strings.Contains(err.Error(), "duplicate key") {
			t.Errorf("duplicate %s: %v", key, err)
		}
	}
}

func TestExcludedHosts(t *testing.T) {
	for _, host := range []string{
		"", ".", "localhost", "a.localhost", "a.lan", "a.home.arpa", "a.internal", "a.local", "a.corp",
		"api.alt", "api.intranet", "a.home", "a.private", "a.localdomain", "foo.onion",
		"a.invalid", "a.test", "a.example", "a.example.com", "example.net", "a.example.org", "api.example.edu",
		" api.a.com", "api.a.com ", "api\na.com", "Api.a.com", "api.a.com.", ".a.com", "a..com", "a.-x.com",
		"api-.x.ai", "a.3com", "a.b_c", "a.1", "api.1.2.3", "0.0.0.0", "127.0.0.1", "10.0.0.1", "8.8.8.8",
		"::1", "[::1]", "https://api.a.com", "api.a.com/path", "a.ai?x", "a.ai#x", "user@a.ai",
		"api.a.com:443", "api.a.com:8080", "a.ai:", "*.a.com", "{region}.a.com", "a.é", "xn--abcd.ai", "a.xn--b",
		strings.Repeat("a", 64) + ".ai", strings.Repeat("abc.", 63) + "ai",
		"api.anthropic.com", "api.openai.com", "chatgpt.com", "api.githubcopilot.com", "api.enterprise.githubcopilot.com",
		"cloudcode-pa.googleapis.com", "daily-cloudcode-pa.googleapis.com", "daily-cloudcode-pa.sandbox.googleapis.com",
		"server.codeium.com", "api.meta.ai", "api.x.ai", "generativelanguage.googleapis.com", "aiplatform.googleapis.com",
		"us-west1-aiplatform.googleapis.com", "us.aiplatform.googleapis.com", "aiplatform.eu.rep.googleapis.com",
		"api.cloudflare.com", "api.llmgateway.io", "api.minimax.cn", "api.minimax.io", "opencode.ai", "api.perplexity.ai",
		"api.stepfun.ai", "api.stepfun.com", "tokenhub.tencentmaas.com", "api.code.umans.ai", "ark.cn-beijing.volces.com",
		"api.z.ai", "open.bigmodel.cn",
	} {
		if eligibleHost(host) {
			t.Errorf("accepted excluded host %q", host)
		}
	}
}
