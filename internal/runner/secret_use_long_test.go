package runner

import (
	"context"
	"strings"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

// A secret that takes too long to type gets that reason, without its text or its length.
func TestTypedSecretTooLong(t *testing.T) {
	const tooLong, noKey = "the secret is too long to type. Use the clipboard or a file.", "the secret has characters that cannot be typed. Use the clipboard or a file."
	for _, isolation := range []string{model.RuntimeRunsc, model.RuntimeRunc} {
		r, id, execs := typingDen(t, isolation)
		for _, tt := range []struct{ name, secret, want string }{
			{"5001 letters", strings.Repeat("a", 5001), ""},
			{"5002 letters", strings.Repeat("a", 5002), tooLong},
			{"10,001 letters", strings.Repeat("a", 10001), tooLong},
			{"not ASCII, with the time of the keymap", strings.Repeat("ü", 4950), tooLong},
			{"a control character", "ab\x01c", noKey},
		} {
			*execs = nil
			err := r.typeSecret(context.Background(), id, []byte(tt.secret), &model.SecretUseResult{})
			if tt.want == "" {
				if err != nil {
					t.Errorf("%s: %v", tt.name, err)
				}
				continue
			}
			if Code(err) != model.ErrConflict || err.Error() != tt.want || len(*execs) != 0 {
				t.Errorf("%s: %v, %d execs", tt.name, err, len(*execs))
			}
		}
	}
}
