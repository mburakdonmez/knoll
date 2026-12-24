package apiclient

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/mburakdonmez/knoll/internal/model"
)

// Error is an API error: the HTTP status and the model.ErrorBody of the response.
type Error struct {
	Status  int
	Code    string // one of the model.Err* constants
	Message string
	Detail  string        // a model.Detail* constant, or ""
	Kind    model.DenKind // image_missing
	Engine  string        // image_missing, engine_not_ready, engine_other
	Command string        // manual_update: what to run on that machine
	// NeedsToken (manual_update): a GitHub token of the node's own (Settings, Updates on that machine)
	// lets it upgrade from here.
	NeedsToken bool
	// RootSetup (manual_update): the upgrade needs root; root access set up once removes the reason.
	RootSetup bool
	// SuggestedPort is a free local port (port_in_use).
	SuggestedPort int
	// Permission is the missing action (missing_permission).
	Permission string
}

func (e *Error) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("%s (HTTP %d)", e.Code, e.Status)
	}
	if e.Command != "" {
		return fmt.Sprintf("%s (%s). Run: %s", e.Message, e.Code, e.Command)
	}
	return fmt.Sprintf("%s (%s)", e.Message, e.Code)
}

func errorFromResponse(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	var body model.ErrorBody
	if err := json.Unmarshal(raw, &body); err == nil && body.Error.Code != "" {
		d := body.Error
		return &Error{Status: resp.StatusCode, Code: d.Code, Message: d.Message, Detail: d.Detail, Kind: d.Kind, Engine: d.Engine, Command: d.Command,
			NeedsToken: d.NeedsToken, RootSetup: d.RootSetup, SuggestedPort: d.SuggestedPort, Permission: d.Permission}
	}
	msg := strings.TrimSpace(string(raw))
	if len(msg) > 300 {
		msg = msg[:300] + "..."
	}
	if msg == "" {
		msg = http.StatusText(resp.StatusCode)
	}
	return &Error{Status: resp.StatusCode, Code: codeForStatus(resp.StatusCode), Message: msg}
}

func codeForStatus(status int) string {
	switch status {
	case http.StatusNotFound:
		return model.ErrNotFound
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return model.ErrBadRequest
	case http.StatusConflict:
		return model.ErrConflict
	case http.StatusUnauthorized:
		return model.ErrUnauthorized
	case http.StatusForbidden:
		return model.ErrForbidden
	case http.StatusServiceUnavailable, http.StatusBadGateway, http.StatusGatewayTimeout:
		return model.ErrUnavailable
	default:
		return model.ErrInternal
	}
}

// ErrorCode returns the API error code of err, or "" when err is not an API error.
func ErrorCode(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// IsNotFound reports whether err is a not_found API error.
func IsNotFound(err error) bool { return ErrorCode(err) == model.ErrNotFound }

// IsBadRequest reports whether err is a bad_request API error.
func IsBadRequest(err error) bool { return ErrorCode(err) == model.ErrBadRequest }

// IsConflict reports whether err is a conflict API error.
func IsConflict(err error) bool { return ErrorCode(err) == model.ErrConflict }

// IsQuotaExceeded reports whether err is a quota_exceeded API error.
func IsQuotaExceeded(err error) bool { return ErrorCode(err) == model.ErrQuotaExceeded }

// IsUnauthorized reports whether err is an unauthorized API error.
func IsUnauthorized(err error) bool { return ErrorCode(err) == model.ErrUnauthorized }

// IsForbidden reports whether err is a forbidden API error.
func IsForbidden(err error) bool { return ErrorCode(err) == model.ErrForbidden }

// IsUnavailable reports whether err is an unavailable API error.
func IsUnavailable(err error) bool { return ErrorCode(err) == model.ErrUnavailable }

// IsImageMissing reports whether err is a 409 image_missing API error: the
// knoll image of kind is not ready on engine. Prepare it, then create again.
func IsImageMissing(err error) (kind model.DenKind, engine string, ok bool) {
	var e *Error
	if errors.As(err, &e) && e.Detail == model.DetailImageMissing {
		return e.Kind, e.Engine, true
	}
	return "", "", false
}

// errorDetail returns the detail of an API error, or "".
func errorDetail(err error) string {
	if e, ok := errors.AsType[*Error](err); ok {
		return e.Detail
	}
	return ""
}

// IsExists reports whether err is a file conflict because the target path exists.
func IsExists(err error) bool { return errorDetail(err) == model.DetailExists }

// IsModified reports whether err is a 412 of a write with if_mtime: the file changed or is gone.
func IsModified(err error) bool { return errorDetail(err) == model.DetailModified }

// IsPermission reports whether err is a file system permission error of the
// den user (not a team rule). As root can work.
func IsPermission(err error) bool { return errorDetail(err) == model.DetailPermission }

// IsNotEmpty reports whether err is a delete of a folder with content without recursive.
func IsNotEmpty(err error) bool { return errorDetail(err) == model.DetailNotEmpty }

// IsPortInUse reports whether err is a 409 port_in_use of a forward, with a
// free local port when the hub found one.
func IsPortInUse(err error) (suggested int, ok bool) {
	if e, ok := errors.AsType[*Error](err); ok && e.Detail == model.DetailPortInUse {
		return e.SuggestedPort, true
	}
	return 0, false
}

// IsManualUpdate reports whether err is a 409 manual_update: Knoll cannot
// update that installation itself; command is what to run there.
func IsManualUpdate(err error) (command string, ok bool) {
	var e *Error
	if errors.As(err, &e) && e.Detail == model.DetailManualUpdate {
		return e.Command, true
	}
	return "", false
}

// IsNeedsUpgrade reports whether err is a needs_upgrade error: the node
// runs a Knoll without the endpoint.
func IsNeedsUpgrade(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Detail == model.DetailNeedsUpgrade
}
