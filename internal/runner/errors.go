package runner

import (
	"context"
	"errors"
	"fmt"

	"github.com/mburakdonmez/knoll/internal/backend"
	"github.com/mburakdonmez/knoll/internal/model"
	"github.com/mburakdonmez/knoll/internal/store"
)

// Error is an error with a model.Err* code. The Node API turns it into a
// status and a model.ErrorDetail (Detail, Kind and Engine included).
type Error struct {
	Code    string
	Message string
	Detail  string        // a model.Detail* constant, or ""
	Kind    model.DenKind // DetailImageMissing
	Engine  string        // DetailImageMissing, DetailEngineNotReady, DetailEngineOther
	answers bool          // DetailEngineNotReady: the engine answers, but its dens are not known
	silent  bool          // DetailEngineNotReady: the engine takes calls and does not answer them (isSilent)
	away    error         // the proof that the engine is away (awayProof), or nil
	proof   bool          // the engine answered that a den did not start (didNotStart)
	tooLong bool          // the typing of a text takes longer than the limit
}

func (e *Error) Error() string { return e.Message }

// ErrClosed is the answer to a call that a closed runner cannot do.
var ErrClosed = errorf(model.ErrUnavailable, "The node changes its settings or stops. Try again.")

// ErrNoTerminal is the error of Terminal in a den that cannot have one on its engine.
var ErrNoTerminal = backend.ErrNoTerminal

// ErrorDetail is the JSON error body of err.
func ErrorDetail(err error) model.ErrorDetail {
	d := model.ErrorDetail{Code: Code(err), Message: err.Error()}
	var e *Error
	if errors.As(err, &e) {
		d.Detail, d.Kind, d.Engine = e.Detail, e.Kind, e.Engine
	}
	return d
}

// imageMissing is 409 conflict with detail image_missing.
func imageMissing(engine string, kind model.DenKind, format string, args ...any) error {
	return &Error{Code: model.ErrConflict, Message: fmt.Sprintf(format, args...), Detail: model.DetailImageMissing, Kind: kind, Engine: engine}
}

// engineNotReady is 409 conflict with detail engine_not_ready.
func engineNotReady(engine string, format string, args ...any) error {
	return &Error{Code: model.ErrConflict, Message: fmt.Sprintf(format, args...), Detail: model.DetailEngineNotReady, Engine: engine}
}

// engineOther is 409 conflict with detail engine_other: the container of rec is in another engine.
func engineOther(rec store.Record) error {
	return &Error{Code: model.ErrConflict, Message: fmt.Sprintf("den %s: %s", rec.Name, engineOtherText(rec)),
		Detail: model.DetailEngineOther, Engine: rec.Engine}
}

func errorf(code, format string, args ...any) error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

func badRequest(format string, args ...any) error {
	return errorf(model.ErrBadRequest, format, args...)
}
func conflict(format string, args ...any) error { return errorf(model.ErrConflict, format, args...) }
func notFound(format string, args ...any) error { return errorf(model.ErrNotFound, format, args...) }

// Code returns the model.Err* code of any error the runner returns.
func Code(err error) string {
	var e *Error
	switch {
	case err == nil:
		return ""
	case errors.As(err, &e):
		return e.Code
	case errors.Is(err, store.ErrNotFound):
		return model.ErrNotFound
	case errors.Is(err, store.ErrNameTaken):
		return model.ErrConflict
	case errors.Is(err, backend.ErrUnavailable):
		return model.ErrUnavailable
	case errors.Is(err, backend.ErrNotRunning), errors.Is(err, backend.ErrConflict), errors.Is(err, backend.ErrNoTerminal):
		return model.ErrConflict
	case errors.Is(err, backend.ErrIsDirectory):
		return model.ErrBadRequest
	case errors.Is(err, backend.ErrNotFound):
		return model.ErrNotFound
	case errors.Is(err, context.DeadlineExceeded):
		return model.ErrUnavailable
	}
	return model.ErrInternal
}
