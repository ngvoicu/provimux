package cliproxy

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/MoeForge/moego/ojson"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// --- The request -------------------------------------------------------------------------------

// keyModelListURL is the list URL of section 4 for the key, "" when its type has none.
func keyModelListURL(kind string, auth *coreauth.Auth) string {
	switch kind {
	case keyKindCompat:
		base := liveModelListBaseURL(auth, "")
		if base == "" {
			return ""
		}
		if strings.HasSuffix(strings.ToLower(base), "/models") {
			return base
		}
		return base + "/models"
	case keyKindClaude:
		base := liveModelListBaseURL(auth, "https://api.anthropic.com")
		if strings.HasSuffix(strings.ToLower(base), "/v1") {
			base = base[:len(base)-len("/v1")]
		}
		return base + "/v1/models?" + url.Values{"limit": {"1000"}}.Encode()
	case keyKindCodex, keyKindXAI, keyKindMeta:
		fallback := ""
		if kind == keyKindMeta {
			fallback = "https://api.meta.ai/v1"
		}
		base := liveModelListBaseURL(auth, fallback)
		if base == "" {
			return ""
		}
		if strings.HasSuffix(strings.ToLower(base), "/v1") {
			return base + "/models"
		}
		return base + "/v1/models"
	case keyKindGemini:
		base := liveModelListBaseURL(auth, "")
		if base == "" {
			return ""
		}
		if strings.HasSuffix(strings.ToLower(base), "/v1beta") {
			base = base[:len(base)-len("/v1beta")]
		}
		return base + "/v1beta/models"
	}
	return ""
}

// errKeyModelListNoURL is a key whose type has a list endpoint but whose entry gives no host.
var errKeyModelListNoURL = errors.New("model list: the key has no base URL")

// fetchKeyModelList asks the key's service and returns its list (ids, display names). get sends a
// request with the key, the entry's headers and its proxy, as the executor does for a model
// request; bare sends it through the same proxy without them, and is used once by an
// openai-compatibility key whose service refuses the key on /models (401 or 403).
func fetchKeyModelList(kind string, auth *coreauth.Auth, get, bare liveModelListGet) (liveModelList, error) {
	rawURL := keyModelListURL(kind, auth)
	if rawURL == "" {
		return liveModelList{}, errKeyModelListNoURL
	}
	now := liveModelListNow()
	switch kind {
	case keyKindCompat:
		body, err := get(rawURL, nil)
		if err != nil && bare != nil {
			if category, status := provimuxLiveListFailureOf(err); category == provimuxLiveFailureHTTP &&
				(status == http.StatusUnauthorized || status == http.StatusForbidden) {
				body, err = bare(rawURL, nil)
			}
		}
		if err != nil {
			return liveModelList{}, err
		}
		return parseOpenAIModelList(body, now)
	case keyKindClaude:
		header := http.Header{}
		header.Set("Anthropic-Version", "2023-06-01")
		body, err := get(rawURL, header)
		if err != nil {
			return liveModelList{}, err
		}
		return parseClaudeLiveModelList(body, now)
	case keyKindCodex, keyKindXAI, keyKindMeta:
		body, err := get(rawURL, nil)
		if err != nil {
			return liveModelList{}, err
		}
		return parseOpenAIModelList(body, now)
	case keyKindGemini:
		var pages [][]byte
		token := ""
		for page := 0; ; page++ {
			if page == geminiLiveModelListMaxPages {
				return liveModelList{}, fmt.Errorf("gemini model list: %w (more than %d pages)", errLiveModelListIncomplete, geminiLiveModelListMaxPages)
			}
			query := url.Values{"pageSize": {geminiLiveModelListPageSize}}
			if token != "" {
				query.Set("pageToken", token)
			}
			body, err := get(rawURL+"?"+query.Encode(), nil)
			if err != nil {
				return liveModelList{}, err
			}
			if !ojson.ValidBytes(body) {
				return liveModelList{}, fmt.Errorf("gemini model list: invalid JSON")
			}
			pages = append(pages, body)
			token = strings.TrimSpace(ojson.GetBytes(body, "nextPageToken").String())
			if token == "" {
				break
			}
		}
		return parseKeyGeminiModelList(pages, now)
	}
	return liveModelList{}, fmt.Errorf("unsupported key list kind %q", kind)
}

// parseOpenAIModelList reads an OpenAI-shaped /models answer as the console's button does
// (provimux-ui src/utils/models.ts): the array data, else models, else the answer itself; an
// entry is a string, or an object whose id is id, else name, model, value; display_name or
// displayName is kept when it differs from the id. An answer that is no list, or names no model,
// is a failed fetch.
func parseOpenAIModelList(body []byte, now time.Time) (liveModelList, error) {
	if !ojson.ValidBytes(body) {
		return liveModelList{}, fmt.Errorf("openai model list: invalid JSON")
	}
	root := ojson.ParseBytes(body)
	var items ojson.Result
	switch {
	case root.IsArray():
		items = root
	case root.Get("data").IsArray():
		items = root.Get("data")
	case root.Get("models").IsArray():
		items = root.Get("models")
	default:
		return liveModelList{}, fmt.Errorf("openai model list: %w", errLiveModelListMalformed)
	}
	list := liveModelList{ids: map[string]struct{}{}, fetchedAt: now}
	for _, item := range items.Array() {
		var id, displayName string
		switch {
		case item.Type == ojson.String:
			id = item.String()
		case item.IsObject():
			for _, field := range []string{"id", "name", "model", "value"} {
				if value := item.Get(field); value.Type == ojson.String && strings.TrimSpace(value.String()) != "" {
					id = value.String()
					break
				}
			}
			for _, field := range []string{"display_name", "displayName"} {
				if value := item.Get(field); value.Type == ojson.String && strings.TrimSpace(value.String()) != "" {
					displayName = strings.TrimSpace(value.String())
					break
				}
			}
		}
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		key := strings.ToLower(id)
		if _, dup := list.ids[key]; dup {
			continue
		}
		list.ids[key] = struct{}{}
		model := &ModelInfo{ID: id, Object: "model"}
		if displayName != id {
			model.DisplayName = displayName
		}
		list.extra = append(list.extra, model)
	}
	if len(list.ids) == 0 {
		return liveModelList{}, errEmptyLiveModelList("openai-compatible service")
	}
	return list, nil
}

// parseKeyGeminiModelList reads every page of a Gemini-style host of the owner's: as Google's list,
// except that a model which states no supportedGenerationMethods is kept (a gateway may not say);
// one that states them without generateContent is not.
func parseKeyGeminiModelList(pages [][]byte, now time.Time) (liveModelList, error) {
	list := liveModelList{ids: map[string]struct{}{}, fetchedAt: now}
	for i, page := range pages {
		if !ojson.ValidBytes(page) {
			return liveModelList{}, fmt.Errorf("gemini model list: invalid JSON")
		}
		root := ojson.ParseBytes(page)
		if models := root.Get("models"); models.Exists() && !models.IsArray() {
			return liveModelList{}, fmt.Errorf("gemini model list: %w", errLiveModelListMalformed)
		}
		if i == len(pages)-1 && strings.TrimSpace(root.Get("nextPageToken").String()) != "" {
			return liveModelList{}, fmt.Errorf("gemini model list: %w", errLiveModelListIncomplete)
		}
		for _, item := range root.Get("models").Array() {
			id := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(item.Get("name").String()), "models/"))
			if id == "" {
				continue
			}
			if methods := item.Get("supportedGenerationMethods"); len(methods.Array()) > 0 && !geminiLiveGenerates(item) {
				continue
			}
			key := strings.ToLower(id)
			if _, dup := list.ids[key]; dup {
				continue
			}
			list.ids[key] = struct{}{}
			model := &ModelInfo{ID: id, Object: "model"}
			if name := strings.TrimSpace(item.Get("displayName").String()); name != id {
				model.DisplayName = name
			}
			list.extra = append(list.extra, model)
		}
	}
	if len(list.ids) == 0 {
		return liveModelList{}, errEmptyLiveModelList("gemini")
	}
	return list, nil
}
