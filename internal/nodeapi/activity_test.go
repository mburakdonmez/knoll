package nodeapi

import (
	"net/http/httptest"
	"testing"

	"github.com/mburakdonmez/knoll/internal/model"
)

// A pointer motion is one detailed entry with its mode, steps, time and the
// final position.
func TestInputEventMotion(t *testing.T) {
	req := httptest.NewRequest("POST", "/api/v1/dens/b1/input", nil)
	body := model.InputRequest{Action: model.InputMove, X: 640, Y: 360, Motion: &model.MotionOptions{Mode: model.MotionRealistic}}
	res := model.InputResult{Mode: model.MotionRealistic, DurationMS: 420, Steps: 25, StepsPerSec: 60, Final: &model.Position{X: 640, Y: 360}}
	e := inputEvent(req, "b1", body, res)
	d := e.Details
	if !e.Detailed || e.Action != "input.api" || d["mode"] != model.MotionRealistic || d["steps"] != 25 ||
		d["steps_per_sec"] != 60 || d["duration_ms"] != int64(420) || d["final_x"] != 640 || d["final_y"] != 360 {
		t.Fatalf("motion entry %+v", e)
	}
	if want := "Input API: move at 640,360 (realistic motion, 25 steps in 420 ms)"; e.Text != want {
		t.Fatalf("text %q, want %q", e.Text, want)
	}
	// An instant move has no motion fields.
	e = inputEvent(req, "b1", model.InputRequest{Action: model.InputMove, X: 1, Y: 2}, model.InputResult{DurationMS: 3})
	if _, ok := e.Details["steps"]; ok || e.Text != "Input API: move at 1,2" {
		t.Fatalf("instant entry %+v", e)
	}
}

// A use of a TOTP secret names what went in (a code or the secret), never
// the code. A plain secret has no value field.
func TestSecretUseEventValue(t *testing.T) {
	req := httptest.NewRequest("POST", "/api/v1/dens/b1/secrets/use", nil)
	body := model.SecretUseRequest{Secret: "gh", Action: model.SecretUseClipboard}
	e := secretUseEvent(req, "b1", body, model.SecretUseResult{Secret: "gh", Value: model.SecretValueOTP})
	if e.Action != "secret.use" || e.Details["value"] != "otp" || e.Text != "Used the secret gh (clipboard, code)" {
		t.Fatalf("otp entry %+v", e)
	}
	e = secretUseEvent(req, "b1", body, model.SecretUseResult{Secret: "gh", Value: model.SecretValueSecret})
	if e.Details["value"] != "secret" || e.Text != "Used the secret gh (clipboard, secret)" {
		t.Fatalf("secret entry %+v", e)
	}
	e = secretUseEvent(req, "b1", body, model.SecretUseResult{Secret: "gh"})
	if _, ok := e.Details["value"]; ok || e.Text != "Used the secret gh (clipboard)" {
		t.Fatalf("plain entry %+v", e)
	}
}
