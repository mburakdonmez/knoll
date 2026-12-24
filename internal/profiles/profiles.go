// Package profiles keeps the client profiles of $KNOLL_HOME/profiles.json:
// one signed-in relay account each, with its session token, plus the name of
// the current profile. The CLI, `knoll mcp`, the local hub and the desktop
// app share the file. Writes go through internal/configfile (process mutex,
// file lock, atomic 0600 writes), so concurrent writers do not lose updates.
package profiles

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/mburakdonmez/knoll/internal/configfile"
	"github.com/mburakdonmez/knoll/internal/model"
)

// FileName is the name of the profile file in $KNOLL_HOME.
const FileName = "profiles.json"

var (
	// ErrNotFound means no profile has the given name.
	ErrNotFound = errors.New("profile not found")
	// ErrNoProfile means no profile is selected because there is none.
	ErrNoProfile = errors.New("no profile: sign in with `knoll login --relay <url>`")
)

// Entry is a profile with its session token. Never print Session.
type Entry struct {
	model.Profile
	Session string `json:"session"`
}

// Store reads and writes one profiles.json.
type Store struct {
	path string
}

// file keys of profiles.json.
const (
	keyCurrent  = "current"
	keyProfiles = "profiles"
)

// Open returns the store of $home/profiles.json. The file is created on the
// first write.
func Open(home string) (*Store, error) {
	if home == "" {
		return nil, errors.New("profiles: empty home directory")
	}
	return &Store{path: filepath.Join(home, FileName)}, nil
}

// Path is the location of profiles.json.
func (s *Store) Path() string { return s.path }

type state struct {
	current string
	entries []Entry
}

func decode(raw map[string]json.RawMessage) (state, error) {
	var st state
	if b, ok := raw[keyCurrent]; ok {
		if err := json.Unmarshal(b, &st.current); err != nil {
			return st, fmt.Errorf("profiles.json %q: %w", keyCurrent, err)
		}
	}
	if b, ok := raw[keyProfiles]; ok {
		if err := json.Unmarshal(b, &st.entries); err != nil {
			return st, fmt.Errorf("profiles.json %q: %w", keyProfiles, err)
		}
	}
	for i := range st.entries {
		st.entries[i].Current = st.entries[i].Name == st.current
	}
	return st, nil
}

func encode(raw map[string]json.RawMessage, st state) error {
	if st.entries == nil {
		st.entries = []Entry{}
	}
	for i := range st.entries {
		st.entries[i].Current = false // derived from "current" on read
	}
	c, err := json.Marshal(st.current)
	if err != nil {
		return err
	}
	p, err := json.Marshal(st.entries)
	if err != nil {
		return err
	}
	raw[keyCurrent] = c
	raw[keyProfiles] = p
	return nil
}

func (st *state) index(name string) int {
	for i := range st.entries {
		if st.entries[i].Name == name {
			return i
		}
	}
	return -1
}

func (s *Store) read() (state, error) {
	raw, err := configfile.ReadFile(s.path)
	if err != nil {
		return state{}, err
	}
	return decode(raw)
}

func (s *Store) update(fn func(st *state) error) error {
	return configfile.UpdateFile(s.path, func(raw map[string]json.RawMessage) error {
		st, err := decode(raw)
		if err != nil {
			return err
		}
		if err := fn(&st); err != nil {
			return err
		}
		return encode(raw, st)
	})
}

// List returns every profile in file order, with Current set.
func (s *Store) List() ([]Entry, error) {
	st, err := s.read()
	if err != nil {
		return nil, err
	}
	if st.entries == nil {
		return []Entry{}, nil
	}
	return st.entries, nil
}

// Get returns the profile with this name, or ErrNotFound.
func (s *Store) Get(name string) (Entry, error) {
	st, err := s.read()
	if err != nil {
		return Entry{}, err
	}
	if i := st.index(name); i >= 0 {
		return st.entries[i], nil
	}
	return Entry{}, fmt.Errorf("%w: %q", ErrNotFound, name)
}

// Current returns the current profile, or ErrNoProfile when there is none.
func (s *Store) Current() (Entry, error) {
	st, err := s.read()
	if err != nil {
		return Entry{}, err
	}
	if i := st.index(st.current); i >= 0 && st.current != "" {
		return st.entries[i], nil
	}
	return Entry{}, ErrNoProfile
}

// Put inserts e, or replaces the profile with the same name. The first
// profile becomes the current one.
func (s *Store) Put(e Entry) error {
	if err := ValidName(e.Name); err != nil {
		return err
	}
	return s.update(func(st *state) error {
		if i := st.index(e.Name); i >= 0 {
			st.entries[i] = e
		} else {
			st.entries = append(st.entries, e)
		}
		if st.index(st.current) < 0 {
			st.current = e.Name
		}
		return nil
	})
}

// Use makes the profile with this name the current one.
func (s *Store) Use(name string) error {
	return s.update(func(st *state) error {
		if st.index(name) < 0 {
			return fmt.Errorf("%w: %q", ErrNotFound, name)
		}
		st.current = name
		return nil
	})
}

// Remove deletes the profile with this name. When it was the current one,
// the first remaining profile becomes current.
func (s *Store) Remove(name string) error {
	return s.remove(name, func(Entry) bool { return true })
}

// RemoveSignIn is Remove for the sign-in that e has. When a newer sign-in replaced e, the profile stays.
func (s *Store) RemoveSignIn(e Entry) error {
	return s.remove(e.Name, func(now Entry) bool { return now.RelayURL == e.RelayURL && now.Session == e.Session })
}

func (s *Store) remove(name string, match func(Entry) bool) error {
	return s.update(func(st *state) error {
		i := st.index(name)
		if i < 0 {
			return fmt.Errorf("%w: %q", ErrNotFound, name)
		}
		if !match(st.entries[i]) {
			return nil
		}
		st.entries = append(st.entries[:i], st.entries[i+1:]...)
		if st.current == name {
			st.current = ""
			if len(st.entries) > 0 {
				st.current = st.entries[0].Name
			}
		}
		return nil
	})
}

// Rename gives a profile a new name and keeps it current when it was.
func (s *Store) Rename(oldName, newName string) error {
	if err := ValidName(newName); err != nil {
		return err
	}
	return s.update(func(st *state) error {
		i := st.index(oldName)
		if i < 0 {
			return fmt.Errorf("%w: %q", ErrNotFound, oldName)
		}
		if oldName == newName {
			return nil
		}
		if st.index(newName) >= 0 {
			return fmt.Errorf("a profile named %q exists", newName)
		}
		st.entries[i].Name = newName
		if st.current == oldName {
			st.current = newName
		}
		return nil
	})
}

// ValidName rejects empty names and names that cannot be one URL path segment.
// A ':' is fine: node refs <profile>:<team>:<node> are parsed from the right.
func ValidName(name string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("profile name is empty")
	}
	if len(name) > 200 || strings.ContainsAny(name, "/\\ \t\r\n") {
		return fmt.Errorf("profile name %q: use no spaces, '/' or '\\'", name)
	}
	return nil
}

// DefaultName is "<email>@<host[:port]>" of the relay URL. A relay URL that
// does not parse is used as it is, without its scheme.
func DefaultName(email, relayURL string) string {
	host := relayURL
	if u, err := url.Parse(relayURL); err == nil && u.Host != "" {
		host = u.Host
	} else {
		host = strings.TrimPrefix(strings.TrimPrefix(host, "https://"), "http://")
		host = strings.TrimRight(host, "/")
	}
	return email + "@" + host
}
