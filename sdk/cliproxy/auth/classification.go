package auth

import (
	"net/url"
	"strings"

	baseauth "github.com/router-for-me/CLIProxyAPI/v8/internal/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"golang.org/x/net/idna"
)

const (
	AuthKindAPIKey = "apikey"
	AuthKindOAuth  = "oauth"

	AuthSourceConfig      = "config"
	AuthSourceFile        = "file"
	AuthSourceGit         = "git"
	AuthSourceMemory      = "memory"
	AuthSourceObjectStore = "objectstore"
	AuthSourcePostgres    = "postgres"

	AttributeAPIKey                      = "api_key"
	AttributeAuthKind                    = "auth_kind"
	AttributeCodexAlphaSearch            = "codex_alpha_search"
	AttributeCodexDisableCloaking        = "codex_disable_cloaking"
	AttributeCodexDisableImageGeneration = "codex_disable_image_generation"
	AttributeConfigIndex                 = "config_index"
	AttributeConfiguredAccountID         = "configured_account_id"
	AttributeHTTPToWebsockets            = "http_to_websockets"
	AttributePath                        = "path"
	AttributeRuntimeOnly                 = "runtime_only"
	AttributeSource                      = "source"
	AttributeSourceBackend               = "source_backend"
	AttributeWeight                      = "weight"
)

// ConfiguredAccountID returns the optional operator-configured logical account
// identifier for configured API keys.
func (a *Auth) ConfiguredAccountID() string {
	return authAttribute(a, AttributeConfiguredAccountID)
}

// AuthKind returns the credential kind using explicit metadata first and legacy
// field-shape fallbacks second.
func (a *Auth) AuthKind() string {
	baseauth.MetadataMu.RLock()
	defer baseauth.MetadataMu.RUnlock()
	return a.authKindLocked()
}

func (a *Auth) authKindLocked() string {
	if a == nil {
		return ""
	}
	if isCodexUseSIWCLocked(a) {
		return AuthKindOAuth
	}
	if kind := explicitAuthKindLocked(a); kind != "" {
		return kind
	}
	if authAttributeLocked(a, AttributeAPIKey) != "" {
		return AuthKindAPIKey
	}
	if authHasOAuthMetadataLocked(a) {
		return AuthKindOAuth
	}
	return ""
}

// baseURLHost returns the host of an API key's base URL in ASCII, lower case: only the host (no credentials, port,
// path or query, since a path can carry an account ID); an internationalised host in its IDNA form
// (bücher.example: xn--bcher-kva.example). ok is false when there is a base URL whose host cannot be given: it does
// not parse, has no host (a URL without a scheme), or does not convert. A login, or a key without a base URL, has no
// host and ok is true.
func (a *Auth) baseURLHost() (host string, ok bool) {
	if a == nil || a.Attributes == nil || a.AuthKind() != AuthKindAPIKey {
		return "", true
	}
	raw := strings.TrimSpace(a.Attributes["base_url"])
	if raw == "" {
		return "", true
	}
	parsed, errParse := url.Parse(raw)
	if errParse != nil {
		return "", false
	}
	host = strings.ToLower(parsed.Hostname())
	if host == "" {
		return "", false
	}
	if !isASCII(host) {
		// An ASCII host is not passed through IDNA: its strict profile rejects valid names (my_gateway.internal, ::1).
		converted, errConvert := idna.Lookup.ToASCII(host)
		if errConvert != nil {
			return "", false
		}
		host = converted
	}
	for i := 0; i < len(host); i++ {
		if host[i] < 0x21 || host[i] > 0x7e {
			return "", false
		}
	}
	return host, true
}

func isASCII(value string) bool {
	for i := 0; i < len(value); i++ {
		if value[i] >= 0x80 {
			return false
		}
	}
	return true
}

// BaseURLHost returns the host of an API key's base URL in ASCII (see baseURLHost), or "" for a login, a key without
// one, or a base URL whose host cannot be given. The model accounts list and the X-CPA-AUTH-HOST response header both
// use it, so they cannot disagree.
func (a *Auth) BaseURLHost() string {
	host, _ := a.baseURLHost()
	return host
}

// AuthStatement returns, as one statement, what names this credential to a client: its kind, its provider and, for
// an API key with a base URL, the host (BaseURLHost). It is the zero statement for a key whose base URL has no host
// that can be given: such a key is never stated as a key without a base URL.
func (a *Auth) AuthStatement() logging.AuthStatement {
	if a == nil {
		return logging.AuthStatement{}
	}
	host, ok := a.baseURLHost()
	if !ok {
		return logging.AuthStatement{}
	}
	return logging.AuthStatement{Kind: a.AuthKind(), Provider: a.Provider, Host: host, Provimux: logging.ProvimuxAnswer{Account: a.ProvimuxAccountMarker()}}
}

// AuthSourceKind returns where the Auth entry came from at runtime.
func (a *Auth) AuthSourceKind() string {
	baseauth.MetadataMu.RLock()
	defer baseauth.MetadataMu.RUnlock()

	if a == nil {
		return ""
	}
	if strings.EqualFold(authAttributeLocked(a, AttributeRuntimeOnly), "true") {
		return AuthSourceMemory
	}
	if source := normalizeAuthSourceKind(authAttributeLocked(a, AttributeSourceBackend)); source != "" {
		return source
	}
	source := authAttributeLocked(a, AttributeSource)
	if source != "" {
		sourceLower := strings.ToLower(source)
		if strings.HasPrefix(sourceLower, AuthSourceConfig+":") {
			return AuthSourceConfig
		}
		if normalized := normalizeAuthSourceKind(source); normalized != "" {
			return normalized
		}
		return AuthSourceFile
	}
	if authAttributeLocked(a, AttributePath) != "" {
		return AuthSourceFile
	}
	if strings.TrimSpace(a.FileName) != "" {
		return AuthSourceFile
	}
	return ""
}

// ResolveFileAuthKind resolves the canonical auth_kind attribute for a
// file-backed credential (plugin-parsed or native), defaulting to OAuth when
// none is detected. Unrecognized non-empty Attributes["auth_kind"] values
// (such as "setup_token") return "" so callers leave them intact.
func ResolveFileAuthKind(a *Auth) string {
	baseauth.MetadataMu.RLock()
	defer baseauth.MetadataMu.RUnlock()

	if a == nil {
		return AuthKindOAuth
	}
	if isCodexUseSIWCLocked(a) {
		return AuthKindOAuth
	}
	if a.Attributes != nil {
		if raw := strings.TrimSpace(a.Attributes[AttributeAuthKind]); raw != "" {
			switch strings.ToLower(raw) {
			case AuthKindAPIKey, "api_key", "api-key":
				return AuthKindAPIKey
			case AuthKindOAuth, "oauth2":
				return AuthKindOAuth
			default:
				return ""
			}
		}
	}
	if kind := a.authKindLocked(); kind != "" {
		return kind
	}
	return AuthKindOAuth
}

// InheritFileAuthKind copies an explicit auth_kind declared in raw file metadata
// onto a plugin-parsed credential when the plugin did not specify an auth_kind
// or static api_key itself (and Codex SIWC is not active).
func InheritFileAuthKind(a *Auth, fileMeta map[string]any) {
	baseauth.MetadataMu.Lock()
	defer baseauth.MetadataMu.Unlock()

	if a == nil || len(fileMeta) == 0 {
		return
	}
	if rawSIWC, hasFileSIWC := fileMeta["use_siwc"]; hasFileSIWC {
		provider := strings.TrimSpace(a.Provider)
		if provider == "" {
			provider, _ = fileMeta["type"].(string)
			provider = strings.TrimSpace(provider)
		}
		if provider == "" || strings.EqualFold(provider, "codex") {
			hasAttrSIWC := a.Attributes != nil && strings.TrimSpace(a.Attributes["use_siwc"]) != ""
			_, hasMetaSIWC := a.Metadata["use_siwc"]
			if !hasAttrSIWC && !hasMetaSIWC {
				if a.Metadata == nil {
					a.Metadata = make(map[string]any, 1)
				}
				a.Metadata["use_siwc"] = rawSIWC
			}
		}
	}
	rawFileKind, _ := fileMeta[AttributeAuthKind].(string)
	rawFileKind = strings.TrimSpace(rawFileKind)
	if rawFileKind != "" && authMetadataStringLocked(a, AttributeAuthKind) == "" {
		if a.Metadata == nil {
			a.Metadata = make(map[string]any, 1)
		}
		a.Metadata[AttributeAuthKind] = rawFileKind
	}
	if a.Attributes != nil {
		attrKind := strings.TrimSpace(a.Attributes[AttributeAuthKind])
		if attrKind != "" && isCodexUseSIWCLocked(a) {
			if strings.TrimSpace(a.Attributes["siwc_prev_auth_kind"]) == "" {
				a.Attributes["siwc_prev_auth_kind"] = attrKind
			}
			if !strings.EqualFold(attrKind, AuthKindOAuth) && authMetadataStringLocked(a, AttributeAuthKind) == "" {
				if a.Metadata == nil {
					a.Metadata = make(map[string]any, 1)
				}
				a.Metadata[AttributeAuthKind] = attrKind
			}
		}
	}
	if normalizeAuthKind(rawFileKind) == AuthKindAPIKey && !isCodexUseSIWCLocked(a) && explicitAuthKindLocked(a) == AuthKindOAuth {
		if a.Attributes == nil {
			a.Attributes = make(map[string]string, 1)
		}
		a.Attributes["plugin_oauth_override"] = "true"
	}
}

// IsExplicitAPIKeyAuth reports whether auth explicitly declares an API-key auth_kind
// (excluding Codex SIWC credentials, which always classify as OAuth).
func IsExplicitAPIKeyAuth(a *Auth) bool {
	baseauth.MetadataMu.RLock()
	defer baseauth.MetadataMu.RUnlock()
	return a != nil && !isCodexUseSIWCLocked(a) && explicitAuthKindLocked(a) == AuthKindAPIKey
}

func explicitAuthKind(a *Auth) string {
	baseauth.MetadataMu.RLock()
	defer baseauth.MetadataMu.RUnlock()
	return explicitAuthKindLocked(a)
}

func explicitAuthKindLocked(a *Auth) string {
	if a == nil {
		return ""
	}
	if kind := normalizeAuthKind(authAttributeLocked(a, AttributeAuthKind)); kind != "" {
		return kind
	}
	if kind := normalizeAuthKind(authMetadataStringLocked(a, AttributeAuthKind)); kind != "" {
		return kind
	}
	return ""
}

func normalizeAuthKind(kind string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case AuthKindAPIKey, "api_key", "api-key":
		return AuthKindAPIKey
	case AuthKindOAuth, "oauth2":
		return AuthKindOAuth
	default:
		return ""
	}
}

func normalizeAuthSourceKind(source string) string {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case AuthSourceConfig:
		return AuthSourceConfig
	case AuthSourceFile, "filesystem":
		return AuthSourceFile
	case AuthSourceGit:
		return AuthSourceGit
	case AuthSourceMemory, "runtime", "runtime_only":
		return AuthSourceMemory
	case AuthSourceObjectStore, "object-store":
		return AuthSourceObjectStore
	case AuthSourcePostgres, "postgresql", "database", "db":
		return AuthSourcePostgres
	default:
		return ""
	}
}

func authHasOAuthMetadataLocked(auth *Auth) bool {
	if auth == nil || len(auth.Metadata) == 0 {
		return false
	}
	for _, key := range []string{"access_token", "refresh_token", "id_token", "email", "token_type", "expires_at", "expired"} {
		if authMetadataStringLocked(auth, key) != "" {
			return true
		}
	}
	if token, ok := auth.Metadata["token"].(map[string]any); ok && len(token) > 0 {
		return true
	}
	if siwc, ok := auth.Metadata["siwc"].(map[string]any); ok && len(siwc) > 0 {
		return true
	}
	if sa, ok := auth.Metadata["service_account"].(map[string]any); ok && len(sa) > 0 {
		return true
	}
	return false
}

func authAttribute(auth *Auth, key string) string {
	baseauth.MetadataMu.RLock()
	defer baseauth.MetadataMu.RUnlock()
	return authAttributeLocked(auth, key)
}

func authAttributeLocked(auth *Auth, key string) string {
	if auth == nil || auth.Attributes == nil {
		return ""
	}
	return strings.TrimSpace(auth.Attributes[key])
}

func authMetadataString(auth *Auth, key string) string {
	baseauth.MetadataMu.RLock()
	defer baseauth.MetadataMu.RUnlock()
	return authMetadataStringLocked(auth, key)
}

func authMetadataStringLocked(auth *Auth, key string) string {
	if auth == nil || auth.Metadata == nil {
		return ""
	}
	switch value := auth.Metadata[key].(type) {
	case string:
		return strings.TrimSpace(value)
	default:
		return ""
	}
}

// CodexModelsForPlan selects a catalog lazily so hosts can use their own
// model registries without maintaining separate plan mappings.
func CodexModelsForPlan[T any](plan string, pro, plus, team, free func() []T) []T {
	switch strings.ToLower(strings.TrimSpace(plan)) {
	case "plus":
		return plus()
	case "team", "business", "go":
		return team()
	case "free":
		return free()
	default:
		return pro()
	}
}
