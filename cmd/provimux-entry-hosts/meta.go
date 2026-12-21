package main

import (
	"bytes"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/MoeForge/moego/json"
)

type metadata struct {
	Contract  int    `json:"contract_version"`
	Dataset   string `json:"dataset_version"`
	Directory struct {
		Providers []string `json:"providers"`
	} `json:"directory"`
	Providers []struct {
		ID     string          `json:"id"`
		Access string          `json:"access"`
		Hosts  json.RawMessage `json:"api_key_hosts"` // omitted is valid, null is not
	} `json:"providers"`
}

// Check object keys before typed decoding can fold case or overwrite a value.
// Unknown fields in the publication are otherwise immaterial.
func decode(raw []byte, dst any) error {
	if !utf8.Valid(raw) {
		return fmt.Errorf("invalid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := checkKeys(dec, "$"); err != nil {
		return err
	}
	return json.Unmarshal(raw, dst)
}

var projectedKeys = map[string][]string{
	"$":           {"contract_version", "dataset_version", "directory", "providers", "sha256"},
	"$.directory": {"providers"},
	"$.providers": {"id", "access", "api_key_hosts"},
}

func checkKeys(dec *json.Decoder, path string) error {
	token, err := dec.Token()
	if err != nil {
		return err
	}
	switch token {
	case json.Delim('{'):
		seen := make(map[string]bool)
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return err
			}
			name, ok := key.(string)
			if !ok || seen[name] {
				return fmt.Errorf("%s: invalid or duplicate key %q", path, name)
			}
			seen[name] = true
			for _, field := range projectedKeys[path] {
				if name != field && strings.EqualFold(name, field) {
					return fmt.Errorf("noncanonical key %q", name)
				}
			}
			if err := checkKeys(dec, path+"."+name); err != nil {
				return err
			}
		}
	case json.Delim('['):
		for dec.More() {
			if err := checkKeys(dec, path); err != nil {
				return err
			}
		}
	default:
		return nil
	}
	_, err = dec.Token()
	return err
}

func parseHosts(raw []byte, dataset string) (map[string]string, error) {
	var meta metadata
	if err := decode(raw, &meta); err != nil {
		return nil, err
	}
	if meta.Contract != 3 || meta.Dataset != dataset {
		return nil, fmt.Errorf("expected contract_version 3 and dataset_version %q", dataset)
	}

	// Directory also includes listing-only providers without a header.
	declared := make(map[string]bool)
	previous := ""
	for _, id := range meta.Directory.Providers {
		if !validID(id) || id <= previous {
			return nil, fmt.Errorf("invalid, duplicate or unsorted directory provider %q", id)
		}
		declared[id] = true
		previous = id
	}
	owners := make(map[string]string)
	previous = ""
	for _, p := range meta.Providers {
		if !declared[p.ID] || p.ID <= previous {
			return nil, fmt.Errorf("undeclared, duplicate or unsorted header %q", p.ID)
		}
		previous = p.ID
		if p.Access != "api" && p.Access != "subscription" && p.Access != "unknown" {
			return nil, fmt.Errorf("%s: invalid access", p.ID)
		}
		if p.Hosts == nil {
			continue
		}
		var hosts []string
		if p.Access != "api" || json.Unmarshal(p.Hosts, &hosts) != nil || len(hosts) == 0 {
			return nil, fmt.Errorf("%s: api_key_hosts requires api access and a nonempty string array", p.ID)
		}
		for i, host := range hosts {
			if !eligibleHost(host) || i > 0 && hosts[i-1] >= host {
				return nil, fmt.Errorf("%s: invalid, protected or unsorted api_key_hosts[%d]", p.ID, i)
			}
			if other, ok := owners[host]; ok {
				return nil, fmt.Errorf("%s assigned to both %s and %s", host, other, p.ID)
			}
			owners[host] = p.ID
		}
	}
	if len(owners) == 0 {
		return nil, fmt.Errorf("no api_key_hosts declared")
	}
	return owners, nil
}

func lower(c byte) bool { return 'a' <= c && c <= 'z' }
func alnum(c byte) bool { return lower(c) || '0' <= c && c <= '9' }

func validID(id string) bool {
	for i := range len(id) {
		if !alnum(id[i]) && (i == 0 || !strings.ContainsRune("._-", rune(id[i]))) {
			return false
		}
	}
	return id != ""
}

// Ownership conflicts from unpublished sources are checked by the publisher.
// Keep known collisions, native authorities and private names out independently.
func eligibleHost(host string) bool {
	if len(host) > 253 || !strings.Contains(host, ".") {
		return false
	}
	for label := range strings.SplitSeq(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' || strings.HasPrefix(label, "xn--") {
			return false
		}
		for i := range len(label) {
			if !alnum(label[i]) && label[i] != '-' {
				return false
			}
		}
	}
	if !lower(host[strings.LastIndexByte(host, '.')+1]) {
		return false // includes IPv4 literals
	}
	for _, domain := range []string{
		"alt", "arpa", "corp", "example", "home", "internal", "intranet", "invalid", "lan",
		"local", "localdomain", "localhost", "onion", "private", "test",
		"example.com", "example.edu", "example.net", "example.org",
		"anthropic.com", "claude.ai", "openai.com", "chatgpt.com", "githubcopilot.com", "googleapis.com",
		"codeium.com", "devin.ai", "meta.ai", "x.ai", "grok.com",
		"api.cloudflare.com", "api.llmgateway.io", "api.minimax.cn", "api.minimax.io", "opencode.ai",
		"api.perplexity.ai", "api.stepfun.ai", "api.stepfun.com", "tokenhub.tencentmaas.com",
		"api.code.umans.ai", "ark.cn-beijing.volces.com", "api.z.ai", "open.bigmodel.cn",
	} {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return false
		}
	}
	return true
}
