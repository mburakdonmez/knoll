package relay

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// SetupCodeFile is the file in the relay home that holds the owner setup
// code of a relay that has no owner yet (mode 0600).
const SetupCodeFile = "relay-setup-code"

// errSetupCode refuses the owner signup of a relay without its owner setup code.
var errSetupCode = errors.New("this relay has no owner yet: the account that becomes its owner needs the owner setup code. " +
	"The person who runs the relay finds it in the output of knoll serve, in the desktop app, or in the file " + SetupCodeFile + " of the relay home")

// SetupCodePath is the owner setup code file of a relay home.
func SetupCodePath(home string) string { return filepath.Join(home, SetupCodeFile) }

// newSetupCode returns a code like "ABCD-EFGH-JKMN-PQRS" (about 79 bits).
func newSetupCode() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("crypto/rand: %v", err))
	}
	var sb strings.Builder
	for i, v := range b {
		if i > 0 && i%4 == 0 {
			sb.WriteByte('-')
		}
		sb.WriteByte(codeAlphabet[int(v)%len(codeAlphabet)])
	}
	return sb.String()
}

// loadSetupCode returns the code of a relay without owner, kept in its file across restarts.
// A relay with an owner has no code.
func (rl *Relay) loadSetupCode(ctx context.Context) (string, error) {
	path := SetupCodePath(rl.cfg.Home)
	unclaimed, err := rl.ownerMissing(ctx)
	if err != nil {
		return "", err
	}
	if !unclaimed {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("remove the owner setup code: %w", err)
		}
		return "", nil
	}
	if b, err := os.ReadFile(path); err == nil {
		if code := strings.TrimSpace(string(b)); len(normalizeCode(code)) == 16 {
			// The relay home is 0700; keep the file 0600 too.
			if err := os.Chmod(path, 0o600); err != nil {
				return "", fmt.Errorf("owner setup code: %w", err)
			}
			return code, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("read the owner setup code: %w", err)
	}
	code := newSetupCode()
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(code+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("write the owner setup code: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return "", fmt.Errorf("write the owner setup code: %w", err)
	}
	return code, nil
}

// SetupCode is the owner setup code while the relay has no owner, else "". Show it only locally.
func (rl *Relay) SetupCode() string {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	return rl.setupCode
}

// checkSetupCode reports whether given is the owner setup code.
func checkSetupCode(given, code string) bool {
	a, b := normalizeCode(given), normalizeCode(code)
	return b != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// ownerMissing reports whether the owner signup needs the setup code: no user
// yet, or no user with the owner email while signups prove no email (O1).
func (rl *Relay) ownerMissing(ctx context.Context) (bool, error) {
	var err error
	switch {
	case rl.cfg.OwnerEmail == "":
		_, err = rl.store.firstUser(ctx)
	case !rl.cfg.RequireEmailVerification:
		_, _, err = rl.store.userByEmail(ctx, rl.cfg.OwnerEmail)
	default:
		return false, nil // verification gates the owner email, and claimEmail clears a squatter
	}
	if errors.Is(err, errNotFound) {
		return true, nil
	}
	return false, err
}

// ownerSignup reports whether a signup with email becomes the relay owner and so needs the setup code.
func (rl *Relay) ownerSignup(email, setup string) bool {
	return setup != "" && (rl.cfg.OwnerEmail == "" || email == rl.cfg.OwnerEmail)
}

// claimFirst checks, in the signup transaction, that the relay still has no
// owner: the owner setup code works for the owner account only.
func (rl *Relay) claimFirst(ctx context.Context, tx *sql.Tx) error {
	q, args := `SELECT COUNT(*) FROM users`, []any{}
	if rl.cfg.OwnerEmail != "" {
		q, args = q+` WHERE email = ?`, []any{rl.cfg.OwnerEmail}
	}
	var n int
	if err := tx.QueryRowContext(ctx, q, args...).Scan(&n); err != nil {
		return fmt.Errorf("count users: %w", err)
	}
	if n > 0 {
		return errSetupCode
	}
	return nil
}

// setupDone forgets the owner setup code after the first account.
func (rl *Relay) setupDone() {
	rl.mu.Lock()
	rl.setupCode = ""
	rl.mu.Unlock()
	if err := os.Remove(SetupCodePath(rl.cfg.Home)); err != nil && !errors.Is(err, os.ErrNotExist) {
		rl.log.Warn("remove the owner setup code", "err", err)
	}
}
