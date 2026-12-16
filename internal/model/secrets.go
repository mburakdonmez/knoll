package model

import "time"

// Secret actions (rules on secret:<name>, secret:* and secret-tag:<tag>).
// ActionUse, ActionDelete and ActionManage are shared with nodes and dens.
const (
	ActionList  = "list"  // see the name and metadata of a secret
	ActionRead  = "read"  // reveal the value
	ActionWrite = "write" // create, update, new version, restore
)

// Secret limits.
const (
	SecretMaxValue    = 64 << 10 // bytes of one value
	SecretMaxName     = 64
	SecretMaxDesc     = 500
	SecretMaxTags     = 16
	SecretMaxRefs     = 64 // secrets attached to one den
	SecretDefaultKeep = 10 // versions kept per secret
	// SecretsDir is the folder of secret files in a den (a tmpfs).
	SecretsDir = "/run/knoll/secrets"
	// SecretsEnvFile is the env file that login and interactive shells source.
	SecretsEnvFile = "/run/knoll/secrets.env"
)

// Secret is the metadata of one team secret. It never carries the value.
type Secret struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	Tags        []string   `json:"tags"`
	Version     int        `json:"version"`  // the current version
	Versions    int        `json:"versions"` // versions kept
	Size        int        `json:"size"`     // bytes of the current value
	Binary      bool       `json:"binary"`   // the current value is not UTF-8 text
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	CreatedBy   *User      `json:"created_by,omitempty"`
	UpdatedBy   *User      `json:"updated_by,omitempty"`
	// Allowed are the caller's actions on the secret.
	Allowed []string `json:"allowed"`
	// UsableBy is the number of team members who may use the secret.
	UsableBy int `json:"usable_by"`
	// Kind is the kind of the current version: plain or totp. Relays older
	// than the totp feature leave it empty (plain).
	Kind string `json:"kind,omitempty"`
	// TOTP is the public part of a totp secret, never the seed.
	TOTP *TOTPInfo `json:"totp,omitempty"`
}

// Secret kinds.
const (
	SecretKindPlain = "plain" // any value
	// SecretKindTOTP is a TOTP seed: an otpauth://totp/ URI or a base32
	// seed. The relay stores it as a normalized otpauth URI and makes the
	// codes (RFC 6238).
	SecretKindTOTP = "totp"
)

// TOTP defaults and limits.
const (
	TOTPDefaultAlgorithm = "SHA1"
	TOTPDefaultDigits    = 6
	TOTPDefaultPeriod    = 30  // seconds
	TOTPMaxPeriod        = 300 // seconds
	// TOTPMinLeft: a code with fewer seconds left is not given out. The
	// relay waits for the next period (at most this long).
	TOTPMinLeft = 3
)

// TOTPInfo is the public part of a TOTP secret: shown in lists, never
// the seed.
type TOTPInfo struct {
	Issuer    string `json:"issuer,omitempty"`
	Account   string `json:"account,omitempty"`
	Algorithm string `json:"algorithm"` // SHA1, SHA256 or SHA512
	Digits    int    `json:"digits"`    // 6 or 8
	Period    int    `json:"period"`    // seconds
}

// SecretOTP is POST /api/v1/teams/{team}/secrets/{name}/otp (relay feature
// totp): the current code of a TOTP secret. It needs use on the secret, not
// read. It never holds the seed.
type SecretOTP struct {
	Name    string `json:"name"`
	Version int    `json:"version"`
	Code    string `json:"code"`
	// ExpiresIn is the number of whole seconds the code stays valid.
	ExpiresIn int       `json:"expires_in"`
	ExpiresAt time.Time `json:"expires_at"`
	Period    int       `json:"period"`
	Digits    int       `json:"digits"`
	// Waited: fewer than TOTPMinLeft seconds were left, so the relay waited
	// for the code of the next period.
	Waited bool `json:"waited,omitempty"`
}

// SecretValue encodings.
const (
	EncodingText   = "text"   // UTF-8 text
	EncodingBase64 = "base64" // any bytes, standard base64
)

// SecretCreateRequest is POST /api/v1/teams/{team}/secrets.
type SecretCreateRequest struct {
	Name        string     `json:"name"`
	Description string     `json:"description,omitempty"`
	Tags        []string   `json:"tags,omitempty"`
	Value       string     `json:"value"`
	Encoding    string     `json:"encoding,omitempty"` // text (default) or base64
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	// Kind is plain (default) or totp (relay feature totp). A totp value is
	// an otpauth://totp/ URI or a base32 seed.
	Kind string `json:"kind,omitempty"`
}

// SecretUpdateRequest is PATCH /api/v1/teams/{team}/secrets/{name}. Nil
// fields stay. A value makes a new version. ClearExpiry removes the expiry.
type SecretUpdateRequest struct {
	Description *string    `json:"description,omitempty"`
	Tags        *[]string  `json:"tags,omitempty"`
	Value       *string    `json:"value,omitempty"`
	Encoding    string     `json:"encoding,omitempty"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	ClearExpiry bool       `json:"clear_expiry,omitempty"`
	// Kind is the kind of the new version: plain or totp. It needs a Value.
	// Empty keeps the kind of the current version.
	Kind string `json:"kind,omitempty"`
}

// SecretRevealRequest is POST /api/v1/teams/{team}/secrets/{name}/reveal.
// Version 0 is the current version.
type SecretRevealRequest struct {
	Version int `json:"version,omitempty"`
}

// SecretValue is the answer of a reveal.
type SecretValue struct {
	Name     string `json:"name"`
	Version  int    `json:"version"`
	Encoding string `json:"encoding"` // text or base64
	Value    string `json:"value"`
}

// SecretVersion is one kept version of a secret.
type SecretVersion struct {
	Version   int       `json:"version"`
	Size      int       `json:"size"`
	Binary    bool      `json:"binary"`
	Current   bool      `json:"current"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy *User     `json:"created_by,omitempty"`
	Kind      string    `json:"kind,omitempty"` // plain or totp
}

// SecretAccess is GET /api/v1/teams/{team}/secrets/{name}/access: the rules
// that match the secret and the actions of each member.
type SecretAccess struct {
	Rules   []Rule               `json:"rules"`
	Members []SecretMemberAccess `json:"members"`
	// Defaults are the member defaults on secrets (team settings).
	Defaults []string `json:"defaults"`
}

// SecretMemberAccess is the effective access of one member.
type SecretMemberAccess struct {
	User    User     `json:"user"`
	Role    Role     `json:"role"`
	Groups  []string `json:"groups"`
	Actions []string `json:"actions"`
}

// Secret audit actions.
const (
	AuditCreate     = "create"
	AuditUpdate     = "update" // metadata only
	AuditVersion    = "version"
	AuditRestore    = "restore"
	AuditReveal     = "reveal"
	AuditUse        = "use" // a node got the value for a den start
	AuditUseDenied  = "use_denied"
	AuditDelete     = "delete"
	AuditAttach     = "attach" // attached to or detached from a den
	AuditRuleAdd    = "rule_add"
	AuditRuleChange = "rule_change"
	AuditRuleRemove = "rule_remove"
	// AuditUseClipboard, AuditUseFile and AuditUseType: a node got the value
	// for a running den, to put it in its clipboard, in a file, or to type it.
	AuditUseClipboard = "use_clipboard"
	AuditUseFile      = "use_file"
	AuditUseType      = "use_type"
	// AuditOTPShow: a person got the current code of a TOTP secret.
	AuditOTPShow = "otp_show"
)

// AuditTeamCreate is the relay audit action of a new team. The detail names the owner.
const AuditTeamCreate = "team_create"

// SecretAuditEntry is one entry of the secret audit log.
type SecretAuditEntry struct {
	ID      int64     `json:"id"`
	At      time.Time `json:"at"`
	TeamID  string    `json:"team_id"`
	Secret  string    `json:"secret"` // name, or a rule resource like secret:* or secret-tag:prod
	Action  string    `json:"action"`
	Version int       `json:"version,omitempty"`
	User    *User     `json:"user,omitempty"`
	NodeID  string    `json:"node_id,omitempty"`
	DenID   string    `json:"den_id,omitempty"`
	From    string    `json:"from,omitempty"` // client IP address
	Detail  string    `json:"detail,omitempty"`
}

// SecretRef attaches one secret to a den: as an environment variable
// (Env) or as a file in SecretsDir (File). Exactly one of them is set.
// Version 0 takes the current version at each start.
type SecretRef struct {
	Secret  string `json:"secret"`
	Version int    `json:"version,omitempty"`
	Env     string `json:"env,omitempty"`
	File    string `json:"file,omitempty"`
}

// DenSecretsRequest is PUT /api/v1/dens/{id}/secrets: the new set of
// attached secrets, applied on the next start.
type DenSecretsRequest struct {
	Secrets []SecretRef `json:"secrets"`
}

// SecretResolveRequest is POST /api/v1/nodes/{id}/secrets/resolve (node
// token): the node asks for the values of one den at its start.
type SecretResolveRequest struct {
	DenID string `json:"den_id"`
	Grant string `json:"grant"`
}

// ResolvedSecret is one value for a den start. Value is raw bytes
// (base64 in JSON).
type ResolvedSecret struct {
	Ref     SecretRef `json:"ref"`
	Version int       `json:"version"`
	Value   []byte    `json:"value"`
}

// SecretResolveResponse is the answer of a resolve.
type SecretResolveResponse struct {
	Secrets []ResolvedSecret `json:"secrets"`
}

// Actions of SecretUseRequest.
const (
	SecretUseClipboard = "clipboard" // the X clipboard of a desktop den
	SecretUseFile      = "file"      // a file in the den, mode 0600
	SecretUseType      = "type"      // type the value on the den display
)

// Values of SecretUseRequest.Value: what a use of a TOTP secret puts into
// the den. Plain secrets ignore it.
const (
	SecretValueOTP    = "otp"    // the current code (the default for TOTP secrets)
	SecretValueSecret = "secret" // the stored otpauth URI
)

// Limits of SecretUseRequest.
const (
	// SecretUseFilePrefix + the secret name is the default path of the file action.
	SecretUseFilePrefix = "/tmp/knoll-secret-"
	SecretUseMinDelay   = 5      // seconds of delete_after_sec and clear_after_sec
	SecretUseMaxDelay   = 86400  // seconds of delete_after_sec and clear_after_sec
	SecretUseMaxPath    = 256    // bytes of a file path
	SecretUseGrantTTL   = 2 * 60 // seconds a use grant of the relay lives
	SecretUseHeader     = "X-Knoll-Secret-Use"
)

// SecretUseRequest is POST /api/v1/dens/{id}/secrets/use (node feature
// secret_use, through a relay): put one team secret into a running den.
// The caller needs use on the den and use on the secret, not read. The
// value goes relay → node → den, never back to the caller.
type SecretUseRequest struct {
	Secret string `json:"secret"`
	// Team is the team of the secret. Empty is the team of the den, the
	// only team that works.
	Team   string `json:"team,omitempty"`
	Action string `json:"action"` // clipboard, file or type
	// Path is the file of the file action. Empty is /run/knoll/secrets/<secret>
	// when the den has that memory file system, else SecretUseFilePrefix +
	// the secret. Else /run/knoll/secrets/<file name>, or an absolute path
	// in /tmp or in the home folder of the den user.
	Path string `json:"path,omitempty"`
	// DeleteAfterSec deletes the file after this time (file action). 0 keeps it.
	// For a code (Value otp) the node deletes it when the code expires, if that is sooner.
	DeleteAfterSec int `json:"delete_after_sec,omitempty"`
	// ClearAfterSec clears the den clipboard after this time when it
	// still holds the value (clipboard action). 0 keeps it. For a code the
	// node clears it when the code expires, if that is sooner.
	ClearAfterSec int `json:"clear_after_sec,omitempty"`
	// Value is otp (empty: the default) or secret, for a TOTP secret (relay
	// feature totp). Plain secrets ignore it.
	Value string `json:"value,omitempty"`
}

// SecretUseResult is the answer of a secret use. It never holds the value.
type SecretUseResult struct {
	Secret   string     `json:"secret"`
	Version  int        `json:"version"`
	Action   string     `json:"action"`
	Path     string     `json:"path,omitempty"`  // file action
	Mode     string     `json:"mode,omitempty"`  // file action: 0600
	Owner    string     `json:"owner,omitempty"` // file action: the den user
	DeleteAt *time.Time `json:"delete_at,omitempty"`
	ClearAt  *time.Time `json:"clear_at,omitempty"`
	Keys     int        `json:"keys,omitempty"` // type action: keys typed
	// Value is otp or secret for a TOTP secret; empty for a plain secret.
	Value string `json:"value,omitempty"`
	// ExpiresAt is when the code expires (Value otp).
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

// SecretUseResolveRequest is POST /api/v1/nodes/{id}/secrets/use (node
// token): the node asks for the value of one secret use. Grant is the one-time
// grant of X-Knoll-Secret-Use. Path is the final file path of the file action.
type SecretUseResolveRequest struct {
	DenID  string `json:"den_id"`
	Grant  string `json:"grant"`
	Secret string `json:"secret"`
	Action string `json:"action"`
	Path   string `json:"path,omitempty"`
}

// SecretUseResolveResponse is the value of a secret use. Value is raw bytes
// (base64 in JSON).
type SecretUseResolveResponse struct {
	Secret  string `json:"secret"`
	Version int    `json:"version"`
	Binary  bool   `json:"binary"`
	Value   []byte `json:"value"`
	// Kind is otp or secret for a TOTP secret, empty for a plain secret.
	Kind string `json:"kind,omitempty"`
	// ExpiresIn is the number of seconds the code stays valid (Kind otp).
	// The node clears or deletes the code then. Nodes older than 0.2.15
	// ignore it and use the delays of the request.
	ExpiresIn int `json:"expires_in,omitempty"`
}

// SecretsInfo is RelayInfo.Secrets. Locked is for everyone: the store is set
// up and waits for the passphrase of the operator (relays from 0.2.17).
// Store, Health and Detail are set only for the relay operator.
type SecretsInfo struct {
	Enabled bool   `json:"enabled"`
	Locked  bool   `json:"locked,omitempty"`
	Store   string `json:"store,omitempty"`
	Health  string `json:"health,omitempty"` // ok, locked, missing_key, error, off
	Detail  string `json:"detail,omitempty"`
}

// SecretsStoreStatus is GET /api/v1/admin/secrets (relay operator). It
// never holds key material or a passphrase.
type SecretsStoreStatus struct {
	Enabled bool   `json:"enabled"`
	Store   string `json:"store"`   // the store kind in use: file, file:plain, keychain, dpapi, secret-service, systemd-creds
	Setting string `json:"setting"` // the setting that applies now: the stored value, else the flag (for example auto)
	// SettingFlag is the --secrets-store flag (or KNOLL_SECRETS_STORE, or
	// secrets_store in config.json); auto when none is set.
	SettingFlag string `json:"setting_flag"`
	// SettingStored: relay.db holds the store setting, and it replaces the flag.
	SettingStored bool   `json:"setting_stored"`
	Health        string `json:"health"`             // ok, locked, missing_key, error, off
	Detail        string `json:"detail"`             // a sentence about the health, with the next step
	Location      string `json:"location,omitempty"` // where the master key is
	// Unlock: the file store keeps the key sealed with a passphrase that the
	// operator types after each start (no --secrets-passphrase-file).
	Unlock   bool       `json:"unlock"`
	KeyID    string     `json:"key_id"`                // id of the current master key
	Keys     int        `json:"keys"`                  // master keys in the key ring
	Created  *time.Time `json:"created_at,omitempty"`  // of the current master key
	KeyMade  *time.Time `json:"key_made_at,omitempty"` // when the relay made its first master key
	Rotated  *time.Time `json:"rotated_at,omitempty"`  // the last rotation, when the key was rotated
	Secrets  int        `json:"secrets"`
	Versions int        `json:"versions"`
	// Warning tells the operator about a setting to change, for example after a migrate.
	Warning string `json:"warning,omitempty"`
	// Clock is the last clock check of the relay (relay feature totp). Nil:
	// no check ran yet.
	Clock *ClockCheck `json:"clock,omitempty"`
}

// SecretsStores is GET /api/v1/admin/secrets/stores: the stores of this
// relay host, checked without side effects.
type SecretsStores struct {
	Stores []SecretsStoreOption `json:"stores"`
}

// SecretsStoreOption is one store of SecretsStores.
type SecretsStoreOption struct {
	Kind      string `json:"kind"`             // auto, file, file:plain, keychain, dpapi, secret-service, systemd-creds
	Available bool   `json:"available"`        // the store works on this relay host now
	Reason    string `json:"reason,omitempty"` // why it does not work, with the next step
	Note      string `json:"note,omitempty"`   // what to know before choosing it
	Picks     string `json:"picks,omitempty"`  // auto: the store that auto picks now
	// Passphrase: choosing this store needs a new passphrase in the request
	// (the file store without a passphrase file).
	Passphrase bool `json:"passphrase,omitempty"`
	// HostSteps are commands for the relay host when the store needs root one time.
	HostSteps *SecretsHostSteps `json:"host_steps,omitempty"`
}

// SecretsHostSteps are shell commands that the operator runs one time on
// the relay host (with sudo). After them the store is available.
type SecretsHostSteps struct {
	Text     string `json:"text"`
	Commands string `json:"commands"` // one command per line
}

// SecretsStoreRequest is POST /api/v1/admin/secrets/store: the stored choice
// replaces the --secrets-store flag, and a loaded master key moves to it.
type SecretsStoreRequest struct {
	Store string `json:"store"` // a store kind; "" uses the --secrets-store flag again
	// Passphrase is the new passphrase of the file store without a
	// passphrase file (12 characters or more).
	Passphrase string `json:"passphrase,omitempty"`
	// Confirm must be true when the master key moves to another store.
	Confirm bool `json:"confirm,omitempty"`
	// ConfirmPlain must be "file:plain" to choose the store without encryption.
	ConfirmPlain string `json:"confirm_plain,omitempty"`
}

// SecretsUnlockRequest is POST /api/v1/admin/secrets/unlock.
type SecretsUnlockRequest struct {
	Passphrase string `json:"passphrase"`
}

// SecretsMigrateRequest is POST /api/v1/admin/secrets/migrate (the
// older form of SecretsStoreRequest, for knoll admin secrets migrate).
type SecretsMigrateRequest struct {
	To string `json:"to"`
	// PassphraseFile is a passphrase file on the relay host for the file
	// store; empty takes the relay setting.
	PassphraseFile string `json:"passphrase_file,omitempty"`
}

// SecretsBackupRequest is POST /api/v1/admin/secrets/export.
type SecretsBackupRequest struct {
	Passphrase string `json:"passphrase"`
}

// SecretsImportRequest is POST /api/v1/admin/secrets/import.
type SecretsImportRequest struct {
	Backup     SecretsBackup `json:"backup"`
	Passphrase string        `json:"passphrase"`
}

// SecretsBackup is a master key ring sealed with a passphrase (Argon2id and
// AES-256-GCM).
type SecretsBackup struct {
	Format     string    `json:"format"` // knoll-secrets-backup-1
	CreatedAt  time.Time `json:"created_at"`
	KeyIDs     []string  `json:"key_ids"`
	KDF        string    `json:"kdf"` // argon2id
	Time       uint32    `json:"time"`
	MemoryKiB  uint32    `json:"memory_kib"`
	Threads    uint8     `json:"threads"`
	Salt       []byte    `json:"salt"`
	Nonce      []byte    `json:"nonce"`
	Ciphertext []byte    `json:"ciphertext"`
}

// ConfirmRequest is the body of a destructive operator call.
type ConfirmRequest struct {
	Confirm bool `json:"confirm"`
}

// ClockMaxSkew is the clock difference above which the relay warns its
// operator: TOTP codes of the relay fail at their services.
const ClockMaxSkew = 5 * time.Second

// ClockCheck compares the relay clock with the HTTP Date header of the
// release source (GitHub or KNOLL_UPDATE_BASE). SecretsStoreStatus.Clock.
type ClockCheck struct {
	CheckedAt time.Time `json:"checked_at"`
	Source    string    `json:"source"` // the host that sent the Date header
	// OffsetMS is the relay clock minus the source clock, in milliseconds.
	// The Date header has a resolution of 1 s.
	OffsetMS int64  `json:"offset_ms"`
	OK       bool   `json:"ok"`              // |offset| is at most ClockMaxSkew
	Error    string `json:"error,omitempty"` // the check failed: the offset is unknown
}
