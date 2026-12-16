package secrets

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Health values of a SecretsStoreStatus.
const (
	HealthOK         = "ok"
	HealthLocked     = "locked"
	HealthMissingKey = "missing_key"
	HealthError      = "error"
	HealthOff        = "off"
)

// SettingOff turns secrets off. The Manager then opens no store.
const SettingOff = "off"

// Errors of the Manager.
var (
	// ErrDisabled means that secrets are off on this relay.
	ErrDisabled = errors.New("secrets are off on this relay")
	// ErrNotLocked refuses an unlock when the key is not locked.
	ErrNotLocked = errors.New("the master key is not locked")
	// ErrNoLock refuses a lock of a store that does not use the unlock model.
	ErrNoLock = errors.New("only the file store without a passphrase file can lock")
)

const lockedDetail = "The master key is sealed with a passphrase, and the relay waits for it. " +
	"Secrets do not work until an operator unlocks them in the relay details (Settings) or with knoll admin secrets unlock."

// ManagerConfig configures NewManager.
type ManagerConfig struct {
	Setting string // the store setting, default "auto"
	Options Options
	Now     func() time.Time
	Logger  *slog.Logger
	// HasData reports whether relay.db holds sealed secrets (a missing key
	// then must not be replaced).
	HasData func(ctx context.Context) (bool, error)
}

// Manager holds the master key ring of the relay and the store that keeps
// it. All methods are safe for concurrent use. The callbacks of Rotate,
// Import and Use run under the Manager lock: they must not call the Manager.
type Manager struct {
	mu      sync.RWMutex
	now     func() time.Time
	log     *slog.Logger
	hasData func(ctx context.Context) (bool, error)
	state
}

// state is the store in use and what it gave.
type state struct {
	setting string
	opts    Options
	kind    string
	store   Store
	ring    *Keyring
	health  string
	detail  string
}

// NewManager opens the store and loads the ring. It never fails: a broken
// store gives Enabled() == false and a Status with the health. On the first
// start (no key and no sealed data) it makes a new ring.
func NewManager(ctx context.Context, cfg ManagerConfig) *Manager {
	m := &Manager{now: cfg.Now, log: cfg.Logger, hasData: cfg.HasData}
	if m.now == nil {
		m.now = time.Now
	}
	if m.log == nil {
		m.log = slog.New(slog.DiscardHandler)
	}
	if m.hasData == nil {
		m.hasData = func(context.Context) (bool, error) { return false, nil }
	}
	st, _ := m.open(ctx, cfg.Setting, cfg.Options)
	m.apply(st)
	m.logState("start")
	return m
}

func (m *Manager) logState(when string) {
	attrs := []any{"store", m.kind, "setting", m.setting, "health", m.health, "when", when}
	switch m.health {
	case HealthOK:
		m.log.Info("secrets: master key loaded", append(attrs, "keys", len(m.ring.Keys))...)
	case HealthOff:
		m.log.Info("secrets: off", attrs...)
	case HealthLocked:
		m.log.Warn("secrets: locked until an operator unlocks them (relay details, Settings, or knoll admin secrets unlock)", attrs...)
	default:
		m.log.Warn("secrets: off", append(attrs, "detail", m.detail)...)
	}
}

// open opens the store of setting and loads (or makes) the ring. It does
// not change m. The error is set when the health is error.
func (m *Manager) open(ctx context.Context, setting string, o Options) (state, error) {
	s := state{setting: strings.TrimSpace(setting), opts: o}
	if s.setting == "" {
		s.setting = KindAuto
	}
	if s.setting == SettingOff {
		s.health, s.detail = HealthOff, "Secrets are off (--secrets-store=off)."
		return s, nil
	}
	s.kind = s.setting
	if s.kind == KindAuto {
		s.kind = AutoKind(o)
	}
	st, err := OpenStore(s.setting, o)
	if err != nil {
		return s.fail(fmt.Sprintf("The %s store does not open: %v.", s.kind, err), err)
	}
	s.store, s.kind = st, st.Kind()
	data, err := st.Load(ctx)
	switch {
	case errors.Is(err, ErrLocked):
		s.health, s.detail = HealthLocked, lockedDetail
		return s, nil
	case errors.Is(err, ErrNoKey):
		has, herr := m.hasData(ctx)
		if herr != nil {
			return s.fail(fmt.Sprintf("Cannot check relay.db for sealed secrets: %v.", herr), herr)
		}
		if has {
			s.health = HealthMissingKey
			s.detail = fmt.Sprintf("The master key is missing from %s. The sealed secrets cannot be read. "+
				"Restore a backup in the relay details (Settings), or run knoll admin secrets import-backup.", st.Describe())
			return s, nil
		}
		if fs, ok := st.(*fileStore); ok && fs.unlockModel() && len(fs.pass) == 0 {
			return s.fail("The file store needs a passphrase. Choose a store in the relay details (Settings), "+
				"or start the relay with --secrets-passphrase-file.", ErrLocked)
		}
		ring, err := NewKeyring(m.now())
		if err != nil {
			return s.fail(fmt.Sprintf("Cannot make a master key: %v.", err), err)
		}
		if err := saveVerified(ctx, st, ring); err != nil {
			ring.Wipe()
			return s.fail(fmt.Sprintf("Cannot save the new master key in %s: %v.", st.Describe(), err), err)
		}
		m.log.Info("secrets: made a new master key", "store", s.kind, "key_id", ring.Current)
		s.ring, s.health, s.detail = ring, HealthOK, okDetail(st)
	case err != nil:
		return s.fail(fmt.Sprintf("Cannot read the master key from %s: %v.", st.Describe(), err), err)
	default:
		ring, err := ParseKeyring(data)
		Zero(data)
		if err != nil {
			return s.fail(fmt.Sprintf("The master key in %s is not valid: %v.", st.Describe(), err), err)
		}
		s.ring, s.health, s.detail = ring, HealthOK, okDetail(st)
	}
	return s, nil
}

func (s state) fail(detail string, err error) (state, error) {
	s.health, s.detail = HealthError, detail
	return s, fmt.Errorf("%s: %w", strings.TrimSuffix(detail, "."), err)
}

// apply makes s the state in use. The caller holds the lock (or is NewManager).
func (m *Manager) apply(s state) {
	if m.ring != nil && m.ring != s.ring {
		m.ring.Wipe()
	}
	if m.store != nil && m.store != s.store {
		forget(m.store)
	}
	m.state = s
}

// enable makes ring the ring in use. The caller holds the lock.
func (m *Manager) enable(ring *Keyring) {
	if m.ring != nil && m.ring != ring {
		m.ring.Wipe()
	}
	m.ring, m.health, m.detail = ring, HealthOK, okDetail(m.store)
}

func okDetail(st Store) string {
	if st.Kind() == KindFilePlain {
		return "WARNING: the master key is stored without encryption in " + st.Describe() +
			". Anyone who can read this file can read every secret. Choose another store."
	}
	return "The master key is in " + st.Describe() + "."
}

// saveVerified saves the ring, loads it back and compares the bytes.
func saveVerified(ctx context.Context, st Store, ring *Keyring) error {
	data := ring.Marshal()
	defer Zero(data)
	if err := st.Save(ctx, data); err != nil {
		return err
	}
	got, err := st.Load(ctx)
	if err != nil {
		return fmt.Errorf("load after save: %w", err)
	}
	defer Zero(got)
	if !bytes.Equal(got, data) {
		return errors.New("the store gave back other bytes than it saved")
	}
	return nil
}

// Enabled reports whether the ring is loaded and secrets work.
func (m *Manager) Enabled() bool {
	if m == nil {
		return false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.ring != nil
}

// Locked reports whether the store waits for the passphrase of the operator.
func (m *Manager) Locked() bool {
	if m == nil {
		return false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.health == HealthLocked
}

// Status is the state of the store. Secrets, Versions, the flag fields and
// Warning stay empty: the relay fills them.
func (m *Manager) Status() model.SecretsStoreStatus {
	if m == nil {
		return model.SecretsStoreStatus{Health: HealthOff, Setting: SettingOff, Detail: "Secrets are off."}
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	s := model.SecretsStoreStatus{Enabled: m.ring != nil, Store: m.kind, Setting: m.setting, Health: m.health, Detail: m.detail,
		Unlock: unlockModel(m.store)}
	if m.store != nil {
		s.Location = m.store.Describe()
	}
	if m.ring != nil {
		cur := m.ring.CurrentKey()
		s.KeyID, s.Keys = cur.ID, len(m.ring.Keys)
		if !cur.CreatedAt.IsZero() {
			t := cur.CreatedAt
			s.Created = &t
		}
		if made := m.ring.Made(); !made.IsZero() {
			s.KeyMade = &made
		}
		if r := m.ring.Rotated; !r.IsZero() {
			s.Rotated = &r
		}
	}
	return s
}

// Seal encrypts plaintext for b with the current master key.
func (m *Manager) Seal(b Binding, plaintext []byte) (Sealed, error) {
	if m == nil {
		return Sealed{}, ErrDisabled
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.ring == nil {
		return Sealed{}, ErrDisabled
	}
	return m.ring.Seal(b, plaintext)
}

// Open decrypts s. The caller zeroes the result after use.
func (m *Manager) Open(b Binding, s Sealed) ([]byte, error) {
	if m == nil {
		return nil, ErrDisabled
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.ring == nil {
		return nil, ErrDisabled
	}
	return m.ring.Open(b, s)
}

// Unlock opens the locked file store with passphrase and loads the ring.
// A wrong passphrase gives ErrBadPassphrase.
func (m *Manager) Unlock(ctx context.Context, passphrase []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	fs, ok := m.store.(*fileStore)
	if m.health != HealthLocked || !ok {
		return ErrNotLocked
	}
	try := &fileStore{path: fs.path, pass: bytes.Clone(passphrase)}
	data, err := try.Load(ctx)
	if err != nil {
		try.forget()
		return err
	}
	ring, err := ParseKeyring(data)
	Zero(data)
	if err != nil {
		try.forget()
		return fmt.Errorf("the master key in %s is not valid: %w", fs.Describe(), err)
	}
	fs.forget()
	m.store = try
	m.enable(ring)
	m.log.Info("secrets: unlocked the master key", "store", m.kind)
	return nil
}

// Lock removes the ring and the passphrase from memory. Only the file
// store of the unlock model can lock: the other stores load the key again
// without help.
func (m *Manager) Lock() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ring == nil || !unlockModel(m.store) {
		return ErrNoLock
	}
	m.ring.Wipe()
	m.ring = nil
	forget(m.store)
	m.health, m.detail = HealthLocked, lockedDetail
	m.log.Info("secrets: locked the master key", "store", m.kind)
	return nil
}

// Rotate adds a key, saves {old,new}, calls rewrap(ring) (which rewraps
// every row in one DB transaction), then saves the ring with only the new
// key. A failure at any step leaves a ring in the store that opens every row.
func (m *Manager) Rotate(ctx context.Context, rewrap func(r *Keyring) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ring == nil {
		return ErrDisabled
	}
	next := m.ring.Clone()
	next.Rotated = m.now().UTC().Truncate(time.Second)
	if _, err := next.Rotate(m.now()); err != nil {
		next.Wipe()
		return fmt.Errorf("make a new master key: %w", err)
	}
	if err := saveVerified(ctx, m.store, next); err != nil {
		next.Wipe()
		return fmt.Errorf("save the new master key in %s: %w", m.store.Describe(), err)
	}
	// The store now holds old and new keys: both rings open every row.
	m.enable(next)
	c := next.Clone()
	err := rewrap(c)
	c.Wipe()
	if err != nil {
		return fmt.Errorf("rewrap the secrets: %w", err)
	}
	final := next.Clone()
	final.Keep()
	if err := saveVerified(ctx, m.store, final); err != nil {
		final.Wipe()
		return fmt.Errorf("remove the old master keys from %s: %w. The secrets use the new key. Rotate again to remove the old keys", m.store.Describe(), err)
	}
	m.enable(final)
	m.log.Info("secrets: rotated the master key", "store", m.kind, "key_id", final.Current)
	return nil
}

// Use makes setting (with o) the store of the master key. Without a loaded
// ring it opens the new store like a start does. With a ring the key moves:
// Use saves it in the new store, loads it back and compares, runs commit,
// and only then deletes it from the old store. A commit error undoes the move.
func (m *Manager) Use(ctx context.Context, setting string, o Options, commit func() error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	setting = strings.TrimSpace(setting)
	if setting == "" {
		setting = KindAuto
	}
	if commit == nil {
		commit = func() error { return nil }
	}
	if m.ring == nil {
		s, err := m.open(ctx, setting, o)
		if err != nil {
			s.drop(m)
			return err
		}
		if err := commit(); err != nil {
			s.drop(m)
			return err
		}
		from := m.kind
		m.apply(s)
		m.log.Info("secrets: changed the store", "from", from, "to", m.kind, "health", m.health)
		return nil
	}
	if setting == SettingOff {
		return errors.New("secrets cannot go off while the relay has a master key")
	}
	return m.move(ctx, setting, o, commit)
}

// drop wipes what s holds that the Manager does not use.
func (s state) drop(m *Manager) {
	if s.ring != nil && s.ring != m.ring {
		s.ring.Wipe()
	}
	if s.store != nil && s.store != m.store {
		forget(s.store)
	}
}

func (m *Manager) move(ctx context.Context, setting string, o Options, commit func() error) error {
	nst, err := OpenStore(setting, o)
	if err != nil {
		return err
	}
	old := m.store
	sameLoc := locationOf(nst) == locationOf(old)
	newPass := unlockModel(nst) && len(o.Passphrase) > 0
	if sameLoc && nst.Kind() == old.Kind() && !newPass {
		// The key stays: only the setting changes.
		if err := commit(); err != nil {
			forget(nst)
			return err
		}
		forget(nst)
		m.setting, m.opts = setting, o
		return nil
	}
	data := m.ring.Marshal()
	defer Zero(data)
	if !sameLoc {
		got, err := nst.Load(ctx)
		switch {
		case errors.Is(err, ErrNoKey):
		case err != nil:
			forget(nst)
			return fmt.Errorf("check %s: %w", nst.Describe(), err)
		default:
			equal := bytes.Equal(got, data)
			Zero(got)
			if !equal {
				forget(nst)
				return fmt.Errorf("%s already holds another master key. Delete it first", nst.Describe())
			}
		}
	}
	undo := func() {
		if sameLoc {
			// The new store wrote over the old bytes: put them back.
			if rerr := old.Save(ctx, data); rerr != nil {
				m.log.Error("secrets: cannot restore the old master key store", "store", old.Kind(), "err", rerr)
			}
		} else if derr := nst.Delete(ctx); derr != nil {
			m.log.Warn("secrets: cannot clean the new store after a failed move", "store", nst.Kind(), "err", derr)
		}
		forget(nst)
	}
	if err := saveVerified(ctx, nst, m.ring); err != nil {
		undo()
		return fmt.Errorf("save the master key in %s: %w", nst.Describe(), err)
	}
	if err := commit(); err != nil {
		undo()
		return err
	}
	m.store, m.kind, m.setting, m.opts = nst, nst.Kind(), setting, o
	m.detail = okDetail(nst)
	if !sameLoc {
		if err := old.Delete(ctx); err != nil {
			m.log.Warn("secrets: the old store still holds the master key", "store", old.Kind(), "where", old.Describe(), "err", err)
		}
	}
	forget(old)
	m.log.Info("secrets: moved the master key", "from", old.Kind(), "to", nst.Kind())
	return nil
}

func locationOf(st Store) string {
	if l, ok := st.(locator); ok {
		return l.location()
	}
	return st.Kind() + ":" + st.Describe()
}

// Export seals the ring with a passphrase.
func (m *Manager) Export(passphrase []byte) (model.SecretsBackup, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.ring == nil {
		return model.SecretsBackup{}, ErrDisabled
	}
	return SealBackup(m.ring, passphrase, m.now())
}

// Import opens the backup and merges it into the current ring (or makes it
// the ring when the key is missing). verify gets the merged ring (relay:
// every sealed row must open with it). Then Import saves and enables.
func (m *Manager) Import(ctx context.Context, b model.SecretsBackup, passphrase []byte, verify func(r *Keyring) error) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.health == HealthLocked {
		return ErrLocked
	}
	if m.store == nil {
		if m.health == HealthOff {
			return ErrDisabled
		}
		return fmt.Errorf("the key store does not work: %s", m.detail)
	}
	r, err := OpenBackup(b, passphrase)
	if err != nil {
		return err
	}
	merged := r
	if m.ring != nil {
		merged = m.ring.Clone()
		merged.Merge(r)
		r.Wipe()
	}
	if verify != nil {
		c := merged.Clone()
		err := verify(c)
		c.Wipe()
		if err != nil {
			merged.Wipe()
			return fmt.Errorf("the backup does not open the secrets: %w", err)
		}
	}
	if err := saveVerified(ctx, m.store, merged); err != nil {
		merged.Wipe()
		return fmt.Errorf("save the master key in %s: %w", m.store.Describe(), err)
	}
	m.enable(merged)
	m.log.Info("secrets: imported a backup", "store", m.kind, "keys", len(merged.Keys))
	return nil
}
