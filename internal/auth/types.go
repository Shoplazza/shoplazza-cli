package auth

import (
	"time"

	"github.com/Shoplazza/shoplazza-cli/v2/internal/client"
	"github.com/Shoplazza/shoplazza-cli/v2/internal/core"
)

// atRefreshMargin is how long before AT expiry we proactively refresh.
const atRefreshMargin = 5 * time.Minute

type Manager struct {
	Config     core.CliConfig
	ConfigPath string
	AuthPath   string
	Client     *client.Client
}

// StoreState is the in-memory state for one store. Token comes from keychain
// ("store:<domain>") and is never serialized to the metadata JSON file.
type StoreState struct {
	Token         string // keychain "store:<domain>" — never serialized
	StoreID       string // numeric store id from the store-AT exchange (sent as ?store_id on app deploy/dev/generate)
	ExpiresAt     string
	GrantedScopes []string
}

// AppState is the in-memory state for one app. Token comes from keychain
// ("app:<client_id>") and is never serialized to the metadata JSON file.
type AppState struct {
	Token     string // keychain "app:<client_id>" — never serialized
	ExpiresAt string
}

// AuthState is the in-memory auth state. UAT, Partner, and per-store / per-app
// tokens come from keychain and are never written to the metadata JSON file.
type AuthState struct {
	Account          string
	UserID           string // login user id (poll/me user_id) — sent as cli-user-id header
	UAT              string // keychain AccountUATKey(account) — never serialized
	Partner          string // keychain AccountPartnerKey(account) — never serialized
	UATExpiresAt     string
	PartnerExpiresAt string
	GrantedScopes    []string // account-level; from the store AT, else what the web login requested
	Stores           map[string]StoreState
	Apps             map[string]AppState
	CurrentStore     string // from the current profile's storeDomain (CliConfig.CurrentStoreDomain())
}

// StoreTokenMeta is the on-disk metadata for one store (no token).
type StoreTokenMeta struct {
	StoreID       string   `json:"store_id,omitempty"` // not sensitive; needed by app deploy/dev/generate
	ExpiresAt     string   `json:"expires_at,omitempty"`
	GrantedScopes []string `json:"granted_scopes,omitempty"`
}

// AppTokenMeta is the on-disk metadata for one app (no token).
type AppTokenMeta struct {
	ExpiresAt string `json:"expires_at,omitempty"`
}

// authMeta is the on-disk metadata. Sensitive tokens live in keychain and are
// intentionally absent from this struct.
type authMeta struct {
	Account          string                    `json:"account,omitempty"`
	UserID           string                    `json:"user_id,omitempty"` // not sensitive; sent as cli-user-id header
	UATExpiresAt     string                    `json:"uat_expires_at,omitempty"`
	PartnerExpiresAt string                    `json:"partner_expires_at,omitempty"`
	GrantedScopes    []string                  `json:"granted_scopes,omitempty"`
	Stores           map[string]StoreTokenMeta `json:"stores,omitempty"`
	Apps             map[string]AppTokenMeta   `json:"apps,omitempty"`
}

// StoreStatus is the safe-to-print per-store view.
type StoreStatus struct {
	TokenAvailable bool   `json:"token_available"`
	ExpiresAt      string `json:"expires_at,omitempty"`
}

// Status is the safe-to-print view of current authentication state.
type Status struct {
	LoggedIn      bool                   `json:"logged_in"`
	Account       string                 `json:"account,omitempty"`
	UserID        string                 `json:"user_id,omitempty"`
	CurrentStore  string                 `json:"current_store"` // always present ("" when no store), like granted_scopes
	GrantedScopes []string               `json:"granted_scopes"`
	UATAvailable  bool                   `json:"uat_available"`
	UATExpiresAt  string                 `json:"uat_expires_at,omitempty"`
	Stores        map[string]StoreStatus `json:"stores,omitempty"`
}

type LoginResult struct {
	Flow         string
	UAT          string
	AuthorizeURL string // non-empty for web flow
	Status       Status
	// StoreWarning is set when a requested --store-domain fails validation at
	// login; login still succeeds but the store is not set as current.
	StoreWarning string
	// StoreToken carries the login-time store exchange result (server prewarm
	// or validation) so the command layer can persist it under the profile
	// key; login no longer writes the legacy account-level store slot.
	StoreToken *storeATBlock
}

// ── HTTP request / response types ────────────────────────────────────────────

type createSessionRequest struct {
	StoreDomain string   `json:"store_domain,omitempty"`
	Scopes      []string `json:"scopes,omitempty"`
}

type createSessionResponse struct {
	SessionID    string `json:"session_id"`
	AuthorizeURL string `json:"authorize_url"`
}

type pollSessionTokenResponse struct {
	Status       string             `json:"status"`
	UAT          string             `json:"uat"`
	UATExpiresAt string             `json:"uat_expires_at"`
	UserID       string             `json:"user_id"`
	Account      string             `json:"account"`
	StoreToken   *storeATBlock      `json:"store_token,omitempty"`
	PartnerToken *partnerTokenBlock `json:"partner_token,omitempty"`
}

type storeATBlock struct {
	AccessToken   string   `json:"access_token"`
	StoreID       string   `json:"store_id"` // string: protojson serializes uint64 as "123"
	StoreDomain   string   `json:"store_domain"`
	GrantedScopes []string `json:"granted_scopes"`
	ATExpiresAt   string   `json:"at_expires_at"`
}

type partnerTokenBlock struct {
	AccessToken string `json:"access_token"`
	PartnerID   string `json:"partner_id"` // string: protojson serializes uint64 as "123"
	ATExpiresAt string `json:"at_expires_at"`
}

type meRequest struct {
	UAT string `json:"uat"`
}

type meResponse struct {
	UserID  string `json:"user_id"`
	Account string `json:"account"`
}

type exchangeStoreATRequest struct {
	UAT         string   `json:"uat"`
	StoreDomain string   `json:"store_domain"`
	Scopes      []string `json:"scopes,omitempty"`
}

// exchangeAppATRequest is the ExchangeAppAT payload. client_secret + partner_id
// come from the Dashboard app-config endpoint and are NEVER persisted locally.
// partner_id is a uint64 in the proto; over the grpc-gateway JSON it is carried
// as a string (protojson's canonical uint64 encoding).
type exchangeAppATRequest struct {
	UAT          string `json:"uat"`
	ClientID     string `json:"client_id"`
	ClientSecret string `json:"client_secret"`
	PartnerID    string `json:"partner_id"`
}

// appATBlock is the ExchangeAppAT response. access_token/client_id are strings;
// partner_id is a uint64 carried as a string by protojson; at_expires_at is a
// google.protobuf.Timestamp, serialized by protojson as an RFC3339 string.
type appATBlock struct {
	AccessToken string `json:"access_token"`
	PartnerID   string `json:"partner_id"`
	ClientID    string `json:"client_id"`
	ATExpiresAt string `json:"at_expires_at"`
}
