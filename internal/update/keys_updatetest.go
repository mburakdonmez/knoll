//go:build updatetest

package update

import (
	"crypto/ed25519"
	"log/slog"
	"os"
)

// TestKeyEnv names the key that an updatetest build trusts instead of the release key.
const TestKeyEnv = "KNOLL_UPDATE_TEST_PUBKEY"

// TestKeyFile holds the test key for a root helper whose service has no TestKeyEnv.
const TestKeyFile = "/etc/knoll/update-test-pubkey"

// TestBrokenEnv names a version (for example v0.2.92) whose server refuses to start: the rollback test.
const TestBrokenEnv = "KNOLL_UPDATE_TEST_BROKEN"

// TestBrokenUpdaterEnv names a version whose updater exits at once, before it takes the run: the fallback test.
const TestBrokenUpdaterEnv = "KNOLL_UPDATE_TEST_BROKEN_UPDATER"

// TestMarkEnv=1 makes the updater add its own version to each step label: the test of who ran the update.
const TestMarkEnv = "KNOLL_UPDATE_TEST_MARK"

func init() {
	testBroken = func(version string) bool { v := os.Getenv(TestBrokenEnv); return v != "" && v == version }
	testBrokenUpdater = func(version string) bool { v := os.Getenv(TestBrokenUpdaterEnv); return v != "" && v == version }
	testMark = func() bool { return os.Getenv(TestMarkEnv) == "1" }
	testKeys = func() []ed25519.PublicKey {
		v := os.Getenv(TestKeyEnv)
		if v == "" {
			b, err := os.ReadFile(TestKeyFile)
			if err != nil {
				return nil
			}
			v = string(b)
		}
		keys, err := ParseKeys([]byte(v))
		if err != nil {
			slog.Error("ignoring the update test key", "err", err)
			return nil
		}
		return keys
	}
}
