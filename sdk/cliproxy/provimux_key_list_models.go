package cliproxy

import (
	"fmt"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/thinking"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/modelcatalog/publication"
	log "github.com/sirupsen/logrus"
)

// --- The merge ---------------------------------------------------------------------------------

type keyLearnedModel struct{ ID, DisplayName string }

// keyRowNames are the lower-case names a key's rows take: the models they name (without a thinking
// suffix) and the names clients use for them (alias, else name).
func keyRowNames[T modelEntry](rows []T) (models, clientNames map[string]struct{}) {
	models, clientNames = map[string]struct{}{}, map[string]struct{}{}
	for _, row := range rows {
		name := strings.TrimSpace(row.GetName())
		if base := strings.ToLower(strings.TrimSpace(thinking.ParseSuffix(name).ModelName)); base != "" {
			models[base] = struct{}{}
		}
		client := strings.TrimSpace(row.GetAlias())
		if client == "" {
			client = name
		}
		if client != "" {
			clientNames[strings.ToLower(client)] = struct{}{}
		}
	}
	return models, clientNames
}

// keyLearnedModels returns the listed ids no row names (3.1, 3.2), in the list's order: not an id
// a row names (its name without a thinking suffix, compared without case), not a row's client name
// (alias, else name), not an id that reads as a thinking suffix, not empty, each once.
func keyLearnedModels[T modelEntry](rows []T, list liveModelList) []keyLearnedModel {
	named, taken := keyRowNames(rows)
	seen := map[string]struct{}{}
	var out []keyLearnedModel
	for _, model := range list.extra {
		if model == nil {
			continue
		}
		id := strings.TrimSpace(model.ID)
		key := strings.ToLower(id)
		if id == "" || thinking.ParseSuffix(id).HasSuffix {
			continue
		}
		if _, listed := list.ids[key]; !listed {
			continue
		}
		_, dup := seen[key]
		_, rowModel := named[key]
		_, rowName := taken[key]
		if dup || rowModel || rowName {
			continue
		}
		seen[key] = struct{}{}
		learned := keyLearnedModel{ID: id}
		if name := strings.TrimSpace(model.DisplayName); name != "" && name != id {
			learned.DisplayName = name
		}
		out = append(out, learned)
	}
	return out
}

// keyUnlistedRows returns the rows whose model the list does not name, by the row's name as written.
func keyUnlistedRows[T modelEntry](rows []T, list liveModelList) []string {
	var out []string
	for _, row := range rows {
		name := strings.TrimSpace(row.GetName())
		if _, listed := list.ids[strings.ToLower(strings.TrimSpace(thinking.ParseSuffix(name).ModelName))]; !listed && name != "" {
			out = append(out, name)
		}
	}
	return out
}

// buildKeyLearnedModels builds one bare row per learned id with the key type's own builder, as the
// row the console's button would save: {name: <id>}, with display-name when the service states one.
func buildKeyLearnedModels(info keyModelListInfo, learned []keyLearnedModel) []*ModelInfo {
	if len(learned) == 0 {
		return nil
	}
	switch info.keyType {
	case "openai-compatibility":
		if info.compat == nil {
			return nil
		}
		entry := config.OpenAICompatibility{Name: info.compat.Name, BaseURL: info.compat.BaseURL}
		for _, model := range learned {
			entry.Models = append(entry.Models, config.OpenAICompatibilityModel{Name: model.ID, DisplayName: model.DisplayName})
		}
		return buildOpenAICompatibilityConfigModels(&entry)
	case "claude":
		rows := make([]config.ClaudeModel, 0, len(learned))
		for _, model := range learned {
			rows = append(rows, config.ClaudeModel{Name: model.ID, DisplayName: model.DisplayName})
		}
		return buildConfigModels(rows, "anthropic", "claude", "claude")
	case "codex", "xai", "meta":
		rows := make([]config.CodexModel, 0, len(learned))
		for _, model := range learned {
			rows = append(rows, config.CodexModel{Name: model.ID, DisplayName: model.DisplayName})
		}
		switch info.keyType {
		case "codex":
			return buildConfigModels(rows, "openai", "openai", "codex")
		case "xai":
			return buildConfigModels(rows, "xai", "xai", "xai")
		}
		return buildConfigModels(rows, "meta", "meta", "meta")
	case "gemini":
		rows := make([]config.GeminiModel, 0, len(learned))
		for _, model := range learned {
			rows = append(rows, config.GeminiModel{Name: model.ID, DisplayName: model.DisplayName})
		}
		return buildConfigModels(rows, "google", "gemini", "gemini")
	}
	return nil
}

// keyHeldModelList returns the key's held list, reading the disk cache once if none is in memory,
// and asks for a fetch when there is none.
func (s *Service) keyHeldModelList(auth *coreauth.Auth, kind string) (liveModelList, bool) {
	s.openLiveModelListCache()
	identity := liveModelListIdentity(auth)
	list, ok := liveModelLists.get(auth.ID, identity)
	if !ok && liveModelLists.loadCached(auth.ID, identity, kind) {
		if list, ok = liveModelLists.get(auth.ID, identity); ok {
			if kind == "gemini" {
				provimuxUpdateLearnedModels(kind)
				log.Info(provimuxLiveLogLine(kind, auth, list))
			} else {
				log.Info(keyModelListLogLine(s.currentConfig(), auth, list))
			}
		}
	}
	if !ok {
		liveModelLists.request(false)
	}
	return list, ok
}

// applyKeyModelList returns models plus the key's learned models, built by its type's builder.
// It adds nothing for a login, a key that is not asked, or a key with no held list (and asks for
// a fetch). For an openai-compatibility key it then applies the entry's excluded-models, whether
// or not anything was added (6.1); the built-in key types get theirs from the line that follows
// the hook. It never changes cfg or the slice it is given.
func (s *Service) applyKeyModelList(cfg *config.Config, auth *coreauth.Auth, models []*ModelInfo) []*ModelInfo {
	info, ok := resolveKeyModelList(cfg, auth)
	if !ok {
		return models
	}
	out := models
	if info.kind != "" {
		if list, held := s.keyHeldModelList(auth, info.kind); held {
			if built := buildKeyLearnedModels(info, keyLearnedModels(info.rows, list)); len(built) > 0 {
				out = make([]*ModelInfo, 0, len(models)+len(built))
				out = append(out, models...)
				out = append(out, built...)
			}
		}
	}
	if info.compat != nil && len(info.compat.ExcludedModels) > 0 {
		out = publication.ApplyExcludedModels(out, info.compat.ExcludedModels)
	}
	return out
}

// --- Log lines ---------------------------------------------------------------------------------

// keyModelListLogName names a key in the log: its entry's name for an openai-compatibility key,
// else its type, and its auth index, which carries no key.
func keyModelListLogName(auth *coreauth.Auth) string {
	name := strings.ToLower(strings.TrimSpace(auth.Provider))
	if _, compatName, compat := openAICompatInfoFromAuth(auth); compat && compatName != "" {
		name = compatName
	}
	return name + " key " + provimuxLiveLogName(auth)
}

// keyModelListLogLine is the line of a key whose list changed:
// "model list for openrouter key c41d9a07…: live, 342 listed, 341 added to 2 configured
// (1 configured not listed: acme/retired-model)".
func keyModelListLogLine(cfg *config.Config, auth *coreauth.Auth, list liveModelList) string {
	info, _ := resolveKeyModelList(cfg, auth)
	learned := keyLearnedModels(info.rows, list)
	line := fmt.Sprintf("model list for %s: live, %d listed, %d added to %d configured", keyModelListLogName(auth),
		len(list.ids), len(learned), len(info.rows))
	if unlisted := keyUnlistedRows(info.rows, list); len(unlisted) > 0 {
		if len(unlisted) > 5 {
			unlisted = append(unlisted[:5:5], "…")
		}
		line += fmt.Sprintf(" (%d configured not listed: %s)", len(keyUnlistedRows(info.rows, list)), strings.Join(unlisted, ", "))
	}
	if list.fromCache {
		line += ", read from the disk cache (list of " + list.fetchedAt.UTC().Format(time.DateOnly) + ")"
	}
	return line
}

// keyModelListKeptText says what a key offers after a failed fetch.
func keyModelListKeptText(authID, identity string) string {
	if list, ok := liveModelLists.get(authID, identity); ok {
		return "keeping the list of " + list.fetchedAt.UTC().Format(time.DateOnly) + " added to the configured models"
	}
	return "keeping the configured models"
}

// --- The fetcher's helpers ---------------------------------------------------------------------

// keyModelListExecutorKey is the executor a key's list request goes through: its provider's, and
// for an openai-compatibility key its entry's.
func keyModelListExecutorKey(auth *coreauth.Auth) string {
	if providerKey, _, compat := openAICompatInfoFromAuth(auth); compat && providerKey != "" {
		return providerKey
	}
	return strings.ToLower(strings.TrimSpace(auth.Provider))
}

// keyListIDs returns the auth IDs whose held list is a key's.
func (st *liveModelListStore) keyListIDs() []string {
	st.mu.Lock()
	defer st.mu.Unlock()
	var ids []string
	for id, list := range st.lists {
		if isKeyModelListKind(list.provider) {
			ids = append(ids, id)
		}
	}
	return ids
}

// refreshKeyRegistrations registers the given keys again, so a key whose list was dropped offers its
// configured models.
func (s *Service) refreshKeyRegistrations(ids []string) {
	if s == nil || s.coreManager == nil {
		return
	}
	for _, id := range ids {
		if current, ok := s.coreManager.GetByID(id); ok && current != nil && !current.Disabled {
			s.refreshModelRegistrationForAuth(current)
		}
	}
}
