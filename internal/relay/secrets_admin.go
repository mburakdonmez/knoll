package relay

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/secrets"
)

// minBackupPassphrase is the shortest passphrase of a key backup.
const minBackupPassphrase = 12

// unlockTries limits passphrase guesses on the whole relay.
const unlockTries = 5

// secretsOptions are the store options of the relay: cfg.SecretsOptions,
// else Dir Home/relay. passFile (a stored passphrase file), else the
// --secrets-passphrase-file flag, fills an empty passphrase file.
func (rl *Relay) secretsOptions(passFile string) secrets.Options {
	var o secrets.Options
	if rl.cfg.SecretsOptions != nil {
		o = *rl.cfg.SecretsOptions
	} else {
		o.Dir = filepath.Join(rl.cfg.Home, "relay")
	}
	if o.PassphraseFile == "" {
		o.PassphraseFile = passFile
	}
	if o.PassphraseFile == "" {
		o.PassphraseFile = rl.cfg.SecretsPassphraseFile
	}
	return o
}

// saveSecretsSetting stores the key store choice in relay.db and in memory.
func (rl *Relay) saveSecretsSetting(ctx context.Context, kind, passFile string) error {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if err := rl.store.setSecretsSetting(ctx, kind, passFile); err != nil {
		return fmt.Errorf("store the setting in relay.db: %w", err)
	}
	if kind == "" {
		passFile = ""
	}
	rl.secretsStored, rl.secretsPassFile = kind, passFile
	return nil
}

// secretsFlag is the store setting of the flag, the environment or config.json.
func (rl *Relay) secretsFlag() string {
	if f := strings.TrimSpace(rl.cfg.SecretsStore); f != "" {
		return f
	}
	return secrets.KindAuto
}

// secretsSetting is the store setting that applies now (the stored choice,
// else the flag) and the stored passphrase file.
func (rl *Relay) secretsSetting() (setting, passFile string, stored bool) {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if rl.secretsStored != "" {
		return rl.secretsStored, rl.secretsPassFile, true
	}
	return rl.secretsFlag(), "", false
}

// openSecrets loads the master key. It never fails: a broken store turns
// secrets off and the status tells why.
func (rl *Relay) openSecrets(ctx context.Context) *secrets.Manager {
	setting, passFile, _ := rl.secretsSetting()
	return secrets.NewManager(ctx, secrets.ManagerConfig{
		Setting: setting,
		Options: rl.secretsOptions(passFile),
		Now:     rl.cfg.Now,
		Logger:  rl.log,
		HasData: func(ctx context.Context) (bool, error) {
			_, n, err := rl.store.secretCounts(ctx)
			return n > 0, err
		},
	})
}

// secretsStatus is the Manager status with the counts of relay.db.
func (rl *Relay) secretsStatus(ctx context.Context) (model.SecretsStoreStatus, error) {
	st := rl.secrets.Status()
	_, _, st.SettingStored = rl.secretsSetting()
	st.SettingFlag = rl.secretsFlag()
	st.Clock = rl.clockStatus()
	var err error
	if st.Secrets, st.Versions, err = rl.store.secretCounts(ctx); err != nil {
		return st, err
	}
	if st.Health == secrets.HealthMissingKey {
		n := strconv.Itoa(st.Secrets) + " secrets cannot"
		if st.Secrets == 1 {
			n = "1 secret cannot"
		}
		st.Detail = strings.Replace(st.Detail, "The sealed secrets cannot", n, 1)
	}
	return st, nil
}

// infoFor is Info, plus the store, health and detail of the secret manager
// when the request carries a valid bearer of the relay operator. Other
// callers get no error.
func (rl *Relay) infoFor(r *http.Request) model.RelayInfo {
	info := rl.Info()
	if !rl.operatorRequest(r) {
		return info
	}
	if st, err := rl.secretsStatus(r.Context()); err == nil {
		info.Secrets.Store, info.Secrets.Health, info.Secrets.Detail = st.Store, st.Health, st.Detail
	}
	return info
}

// operatorRequest authenticates silently and reports whether the caller is
// the relay operator.
func (rl *Relay) operatorRequest(r *http.Request) bool {
	tok := requestToken(r)
	if tok == "" {
		return false
	}
	var u userRow
	var tokenTeam string
	var err error
	if strings.HasPrefix(tok, prefixAPI) {
		var t apiToken
		u, t, err = rl.store.apiTokenUser(r.Context(), tok)
		tokenTeam = t.team
	} else {
		u, _, err = rl.store.sessionUser(r.Context(), tok)
	}
	if err != nil || u.Disabled || tokenTeam != "" {
		return false
	}
	ok, err := rl.isOperator(r.Context(), u.ID)
	return err == nil && ok
}

// secretsOff answers 503 when secrets are off and reports whether it did.
func (rl *Relay) secretsOff(w http.ResponseWriter, r *http.Request, userID string) bool {
	if rl.secrets.Enabled() {
		return false
	}
	op, err := rl.isOperator(r.Context(), userID)
	return rl.secretsOffFor(w, err == nil && op)
}

// secretsOffFor is secretsOff with a known operator flag. Only the operator
// sees the detail of the store.
func (rl *Relay) secretsOffFor(w http.ResponseWriter, operator bool) bool {
	if rl.secrets.Enabled() {
		return false
	}
	st := rl.secrets.Status()
	msg := "Secrets are off on this relay: the relay operator must set up a key store"
	if st.Health == secrets.HealthLocked {
		msg = "Secrets are locked on this relay until an operator unlocks them"
	}
	if operator && st.Detail != "" {
		msg = "Secrets are off on this relay: " + st.Detail
		if st.Health == secrets.HealthLocked {
			msg = "Secrets are locked on this relay: " + st.Detail
		}
	}
	writeError(w, http.StatusServiceUnavailable, model.ErrUnavailable, msg)
	return true
}

func (rl *Relay) writeSecretsStatus(w http.ResponseWriter, r *http.Request, warning string) {
	st, err := rl.secretsStatus(r.Context())
	if err != nil {
		rl.internal(w, err)
		return
	}
	st.Warning = warning
	writeJSON(w, http.StatusOK, st)
}

func (rl *Relay) handleAdminSecrets(w http.ResponseWriter, r *http.Request, _ *caller) {
	rl.writeSecretsStatus(w, r, "")
}

func (rl *Relay) handleAdminSecretsRotate(w http.ResponseWriter, r *http.Request, c *caller) {
	var req model.ConfirmRequest
	if !decodeOptionalJSON(w, r, &req) {
		return
	}
	if !req.Confirm {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "Send confirm: true to rotate the master key.")
		return
	}
	if rl.secretsOffFor(w, true) {
		return
	}
	ctx := r.Context()
	if err := rl.secrets.Rotate(ctx, func(k *secrets.Keyring) error { return rl.store.rewrapAll(ctx, k) }); err != nil {
		rl.log.Error("rotate the master key", "err", err)
		writeError(w, http.StatusInternalServerError, model.ErrInternal, "The rotation failed: "+err.Error())
		return
	}
	rl.auditStore(r, c, "key_rotate", "new master key "+rl.secrets.Status().KeyID)
	rl.writeSecretsStatus(w, r, "")
}

// handleAdminSecretsMigrate is the older form of handleAdminSecretsStore
// (knoll admin secrets migrate): it needs a loaded key, and the file store
// takes its passphrase from a file on the relay host.
func (rl *Relay) handleAdminSecretsMigrate(w http.ResponseWriter, r *http.Request, c *caller) {
	var req model.SecretsMigrateRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	to := strings.TrimSpace(req.To)
	if to == "" || to == secrets.SettingOff {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "to: name a store ("+strings.Join(secrets.Kinds, ", ")+")")
		return
	}
	if rl.secretsOffFor(w, true) {
		return
	}
	if to == secrets.KindFile && req.PassphraseFile == "" && rl.secretsOptions("").PassphraseFile == "" {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "The file store needs --passphrase-file, or run knoll admin secrets use file to type a passphrase.")
		return
	}
	rl.useStore(w, r, c, model.SecretsStoreRequest{Store: to, Confirm: true, ConfirmPlain: secrets.KindFilePlain}, strings.TrimSpace(req.PassphraseFile))
}

// handleAdminSecretsStores is GET /api/v1/admin/secrets/stores.
func (rl *Relay) handleAdminSecretsStores(w http.ResponseWriter, r *http.Request, _ *caller) {
	_, passFile, _ := rl.secretsSetting()
	writeJSON(w, http.StatusOK, model.SecretsStores{Stores: secrets.Probe(r.Context(), rl.secretsOptions(passFile))})
}

// handleAdminSecretsStore is POST /api/v1/admin/secrets/store.
func (rl *Relay) handleAdminSecretsStore(w http.ResponseWriter, r *http.Request, c *caller) {
	var req model.SecretsStoreRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	rl.useStore(w, r, c, req, "")
}

// useStore makes req.Store the key store ("" : the flag), stores the
// choice in relay.db and writes the audit. passFile is a passphrase file
// on the relay host for the file store.
func (rl *Relay) useStore(w http.ResponseWriter, r *http.Request, c *caller, req model.SecretsStoreRequest, passFile string) {
	ctx := r.Context()
	pass := []byte(req.Passphrase)
	defer secrets.Zero(pass)
	store := strings.TrimSpace(req.Store)
	if store == secrets.SettingOff || store != "" && !slices.Contains(secrets.Kinds, store) {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "store: name a store ("+strings.Join(secrets.Kinds, ", ")+"), or \"\" for the --secrets-store flag")
		return
	}
	setting := store
	if setting == "" {
		setting = rl.secretsFlag()
	}
	o := rl.secretsOptions(passFile)
	kind := setting
	if kind == secrets.KindAuto {
		kind = secrets.AutoKind(o)
	}
	if kind == secrets.KindFilePlain && req.ConfirmPlain != secrets.KindFilePlain {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "The file:plain store keeps the key without encryption. Send confirm_plain: \"file:plain\" to choose it.")
		return
	}
	if kind == secrets.KindFile && o.PassphraseFile == "" {
		if len(pass) < minBackupPassphrase {
			writeError(w, http.StatusBadRequest, model.ErrBadRequest, "The file store needs a passphrase of 12 characters or more.")
			return
		}
		o.Passphrase = pass
	}
	before, err := rl.secretsStatus(ctx)
	if err != nil {
		rl.internal(w, err)
		return
	}
	if !req.Confirm && (before.Enabled || before.Secrets > 0) {
		msg := "The master key moves to the new store. Send confirm: true to go on."
		if !before.Enabled {
			msg = "relay.db has " + strconv.Itoa(before.Secrets) + " secrets and no loaded key: the new store starts without the key. Send confirm: true to go on."
		}
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, msg)
		return
	}
	err = rl.secrets.Use(ctx, setting, o, func() error { return rl.saveSecretsSetting(ctx, store, passFile) })
	switch {
	case errors.Is(err, secrets.ErrBadPassphrase):
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "The passphrase does not open the key file of the file store.")
		return
	case err != nil:
		writeError(w, http.StatusConflict, model.ErrConflict, "The master key stays where it is: "+err.Error())
		return
	}
	after := rl.secrets.Status()
	label := setting
	if store == "" {
		label = "the --secrets-store flag (" + setting + ")"
	}
	rl.auditStore(r, c, "key_store", fmt.Sprintf("%s to %s, setting %s, health %s", dashIfEmpty(before.Store), dashIfEmpty(after.Store), label, after.Health))
	rl.writeSecretsStatus(w, r, "")
}

func dashIfEmpty(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// handleAdminSecretsUnlock is POST /api/v1/admin/secrets/unlock.
func (rl *Relay) handleAdminSecretsUnlock(w http.ResponseWriter, r *http.Request, c *caller) {
	var req model.SecretsUnlockRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	pass := []byte(req.Passphrase)
	defer secrets.Zero(pass)
	if wait, ok := rl.unlockRate.allow("unlock"); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
		writeError(w, http.StatusTooManyRequests, model.ErrUnavailable, "too many attempts, try again later")
		return
	}
	err := rl.secrets.Unlock(r.Context(), pass)
	switch {
	case errors.Is(err, secrets.ErrNotLocked):
		writeError(w, http.StatusConflict, model.ErrConflict, "The master key is not locked.")
		return
	case errors.Is(err, secrets.ErrBadPassphrase):
		rl.auditStore(r, c, "key_unlock_failed", "wrong passphrase")
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "The passphrase is not correct.")
		return
	case err != nil:
		writeError(w, http.StatusConflict, model.ErrConflict, "The unlock failed: "+err.Error())
		return
	}
	rl.auditStore(r, c, "key_unlock", "")
	rl.writeSecretsStatus(w, r, "")
}

// handleAdminSecretsLock is POST /api/v1/admin/secrets/lock.
func (rl *Relay) handleAdminSecretsLock(w http.ResponseWriter, r *http.Request, c *caller) {
	var req model.ConfirmRequest
	if !decodeOptionalJSON(w, r, &req) {
		return
	}
	if !req.Confirm {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "Send confirm: true to lock the secrets.")
		return
	}
	if err := rl.secrets.Lock(); err != nil {
		writeError(w, http.StatusConflict, model.ErrConflict, "Only the file store with a typed passphrase can lock, and only when it is unlocked.")
		return
	}
	rl.auditStore(r, c, "key_lock", "")
	rl.writeSecretsStatus(w, r, "")
}

// auditStore writes an audit entry of the key store (no team, no secret).
func (rl *Relay) auditStore(r *http.Request, c *caller, action, detail string) {
	rl.audit(r.Context(), auditRow{Action: action, UserID: c.user.ID, UserEmail: c.user.Email, From: clientIP(r), Detail: detail})
}

func (rl *Relay) handleAdminSecretsExport(w http.ResponseWriter, r *http.Request, c *caller) {
	var req model.SecretsBackupRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if len(req.Passphrase) < minBackupPassphrase {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "The passphrase must have at least 12 characters.")
		return
	}
	if rl.secretsOffFor(w, true) {
		return
	}
	pass := []byte(req.Passphrase)
	defer secrets.Zero(pass)
	b, err := rl.secrets.Export(pass)
	if err != nil {
		rl.internal(w, err)
		return
	}
	rl.log.Info("secrets: exported a key backup", "keys", len(b.KeyIDs))
	rl.auditStore(r, c, "key_backup", strconv.Itoa(len(b.KeyIDs))+" master keys")
	writeJSON(w, http.StatusOK, b)
}

func (rl *Relay) handleAdminSecretsImport(w http.ResponseWriter, r *http.Request, c *caller) {
	var req model.SecretsImportRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	ctx := r.Context()
	pass := []byte(req.Passphrase)
	defer secrets.Zero(pass)
	err := rl.secrets.Import(ctx, req.Backup, pass, func(k *secrets.Keyring) error { return rl.verifySealed(ctx, k) })
	switch {
	case errors.Is(err, secrets.ErrBadPassphrase):
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "The passphrase does not open this backup.")
		return
	case errors.Is(err, secrets.ErrDisabled):
		rl.secretsOffFor(w, true)
		return
	case errors.Is(err, secrets.ErrLocked):
		writeError(w, http.StatusConflict, model.ErrConflict, "The secrets are locked. Unlock them first, or choose another store.")
		return
	case err != nil:
		writeError(w, http.StatusConflict, model.ErrConflict, "The import failed: "+err.Error())
		return
	}
	rl.log.Info("secrets: imported a key backup")
	rl.auditStore(r, c, "key_restore", strconv.Itoa(len(req.Backup.KeyIDs))+" master keys from a backup of "+req.Backup.CreatedAt.UTC().Format("2006-01-02"))
	rl.writeSecretsStatus(w, r, "")
}

// verifySealed checks that every sealed version opens with k.
func (rl *Relay) verifySealed(ctx context.Context, k *secrets.Keyring) error {
	rows, err := rl.store.allSealed(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		pt, err := k.Open(row.Binding, row.Sealed)
		if err != nil {
			return errors.New(strconv.Itoa(len(rows)) + " sealed versions, and at least one does not open")
		}
		secrets.Zero(pt)
	}
	return nil
}

func (rl *Relay) handleAdminSecretsAudit(w http.ResponseWriter, r *http.Request, _ *caller) {
	q := r.URL.Query()
	limit, ok := auditLimit(w, r)
	if !ok {
		return
	}
	out, err := rl.store.auditEntries(r.Context(), auditFilter{TeamID: q.Get("team"), Secret: q.Get("secret"), Limit: limit})
	if err != nil {
		rl.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// auditLimit reads ?limit= (default 200, at most 1000).
func auditLimit(w http.ResponseWriter, r *http.Request) (int, bool) {
	v := r.URL.Query().Get("limit")
	if v == "" {
		return 200, true
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "limit must be a number from 1 to 1000")
		return 0, false
	}
	return min(n, 1000), true
}
