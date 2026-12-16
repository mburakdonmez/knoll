package model

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// errTrailingJSON refuses a body with more data after its JSON value.
var errTrailingJSON = errors.New("unexpected data after the JSON value")

// DecodeJSON decodes the one JSON value of r into v and refuses data after it.
// The relay checks and the node runs a body with it, so both read the same value.
func DecodeJSON(r io.Reader, v any) error {
	dec := json.NewDecoder(r)
	if err := dec.Decode(v); err != nil {
		return err
	}
	switch _, err := dec.Token(); {
	case errors.Is(err, io.EOF):
		return nil
	case err == nil:
		return errTrailingJSON
	default:
		return fmt.Errorf("%w: %w", errTrailingJSON, err)
	}
}
