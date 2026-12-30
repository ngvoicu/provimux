package session

import (
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
)

type KeeperIdentity struct {
	Family, Role                                           string
	Session, Agent, ParentAgent, ParentSession, ForkSource string
}

// ProvimuxKeeperIdentity reads explicit evidence before affinity encodes, bounds
// or aliases it. The caller treats every unresolved identity as ambiguous.
func ProvimuxKeeperIdentity(headers http.Header, body []byte) (KeeperIdentity, bool) {
	return provimuxKeeperIdentity(headers, body)
}

// ProvimuxKeeperResponsesIdentity also reads X-Client-Request-Id, the session
// a Pi Responses turn carries, as one more Pi session carrier. A value that
// disagrees with another carrier leaves the identity ambiguous.
func ProvimuxKeeperResponsesIdentity(headers http.Header, body []byte) (KeeperIdentity, bool) {
	return provimuxKeeperIdentity(headers, body, "X-Client-Request-Id")
}

func provimuxKeeperIdentity(headers http.Header, body []byte, piCarriers ...string) (KeeperIdentity, bool) {
	root, ok := keeperpin.Object(body)
	if !ok {
		return KeeperIdentity{}, false
	}
	var id KeeperIdentity
	var native, pi string
	put := func(dst *string, value string) {
		if !keeperIdentityValue(value) || (*dst != "" && *dst != value) {
			ok = false
			return
		}
		*dst = strings.Clone(value)
	}
	header := func(dst *string, names ...string) {
		for _, name := range names {
			values := keeperpin.Values(headers, name)
			if len(values) > 1 {
				ok = false
			} else if len(values) == 1 {
				put(dst, values[0])
			}
		}
	}
	fields := func(obj ojson.Result, dst *string, names ...string) {
		for _, name := range names {
			value := obj.Get(name)
			if value.Exists() {
				if value.Type != ojson.String {
					ok = false
					continue
				}
				put(dst, value.String())
			}
		}
	}
	header(&native, "X-Claude-Code-Session-Id")
	header(&pi, append([]string{"X-Session-Affinity", "X-Session-Id"}, piCarriers...)...)
	header(&id.Agent, "X-Claude-Code-Agent-Id", "X-Agent-Id", "X-Subagent-Id")
	header(&id.ParentAgent, "X-Claude-Code-Parent-Agent-Id", "X-Parent-Agent-Id")
	header(&id.ParentSession, "X-Claude-Code-Parent-Session-Id", "X-Parent-Session-Id", "X-Parent-Session", "X-Parent-Id", "X-Parent-Thread-Id")
	header(&id.ForkSource, "X-Forked-From-Session-Id", "X-Forked-From-Thread-Id", "X-Forked-From-Id")
	metadata := root.Get("metadata")
	if metadata.Exists() && !metadata.IsObject() {
		ok = false
	}
	if user := metadata.Get("user_id"); user.Exists() {
		trimmed := strings.TrimSpace(user.String())
		if user.Type != ojson.String || len(user.String()) > 4096 {
			ok = false
		} else if strings.HasPrefix(trimmed, "{") {
			decoded, valid := keeperpin.Object([]byte(trimmed))
			if !valid || !decoded.Get("session_id").Exists() {
				ok = false
			}
			fields(decoded, &native, "session_id")
			fields(decoded, &id.ParentSession, "parent_session_id", "parent_id")
			fields(decoded, &id.ParentAgent, "parent_agent_id")
			fields(decoded, &id.Agent, "agent_id", "subagent_id")
			fields(decoded, &id.ForkSource, "forked_from_id", "forked_from_session_id")
		} else if matches := legacyClaudeSessionPattern.FindStringSubmatch(trimmed); len(matches) >= 2 {
			put(&native, matches[1])
		} else if user.String() != "" {
			ok = false
		}
	}
	for _, obj := range []ojson.Result{root, metadata, root.Get("extra_body")} {
		var sessionID string
		fields(obj, &sessionID, "session_id", "sessionId", "sessionID")
		if sessionID != "" {
			if native != "" {
				put(&native, sessionID)
			} else {
				put(&pi, sessionID)
			}
		}
		fields(obj, &id.Agent, "agent_id", "agentId", "subagent_id", "subagentId")
		fields(obj, &id.ParentAgent, "parent_agent_id", "parentAgentId", "parent_subagent_id", "parentSubagentId")
		fields(obj, &id.ParentSession, "parent_session_id", "parentSessionId", "parentSessionID", "parent_session", "parentSession", "parent_thread_id", "parentThreadId", "parentThreadID", "parent_id", "parentId", "parentID")
		fields(obj, &id.ForkSource, "forked_from_thread_id", "forked_from_id", "forked_from_session_id", "forkSource.sessionId", "fork_source.session_id", "previousSessionId", "previous_session_id")
		for _, name := range []string{"child_session_id", "childSessionId", "parent_conversation_id", "parentConversationId", "parentConversationID", "parent_task_id", "parentTaskId", "parentTaskID", "parent_action_id", "parentActionId", "parentActionID", "root_session_id", "cascade_id", "subagent_kind", "agent_name", "request", "labels.cascade_id", "labels.parent_cascade_id", "labels.root_cascade_id"} {
			if obj.Get(name).Exists() {
				ok = false
			}
		}
	}
	// A declared execution alias is evidence only when it agrees without
	// decoding the affinity selector's concatenated keys.
	if native != "" && pi != "" && native != pi {
		ok = false
	}
	id.Family, id.Session = "pi", pi
	if native != "" {
		id.Family, id.Session = "native", native
	}
	id.Role = "root"
	if id.Agent != "" && id.Agent != "main" {
		id.Role = "child"
		if id.ParentAgent == id.Agent || id.ForkSource != "" {
			ok = false
		}
	} else if id.ForkSource != "" {
		id.Role = "fork"
		if id.ForkSource == id.Session || id.ParentAgent != "" || (id.ParentSession != "" && id.ParentSession != id.ForkSource) {
			ok = false
		}
		id.Agent, id.ParentSession = "", ""
	} else {
		id.Agent = ""
		if id.ParentSession != "" || id.ParentAgent != "" {
			ok = false
		}
	}
	if id.Role == "root" {
		if upstream, found := ExtractSessionInfo(headers, body, nil); found && (upstream.IsSubagent || upstream.IsFork) {
			ok = false
		}
	}
	return id, ok && id.Session != ""
}

func keeperIdentityValue(value string) bool {
	if len(value) == 0 || len(value) > 256 || !utf8.ValidString(value) || strings.TrimSpace(value) != value {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) || unicode.IsSpace(r) || r == ',' {
			return false
		}
	}
	return true
}
