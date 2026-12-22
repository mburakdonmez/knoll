package mcp

import (
	"bytes"
	"context"
	"encoding/json"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mburakdonmez/knoll/internal/model"
)

// oldModes are the old names of the mode human, by the tool argument that has the mode.
var oldModes = []struct{ arg, old, name string }{
	{"typing", model.LegacyTypingHuman, model.TypingHuman},
	{"motion", model.LegacyMotionHuman, model.MotionHuman},
}

// renameOldModes lets an agent with an old skill or a cached tool schema use the old mode names. The SDK checks
// the arguments against the tool schema, which lists only the new name, so the rename comes before that check.
func renameOldModes(next sdk.MethodHandler) sdk.MethodHandler {
	return func(ctx context.Context, method string, req sdk.Request) (sdk.Result, error) {
		if r, ok := req.(*sdk.CallToolRequest); ok && r.Params != nil {
			for _, m := range oldModes {
				r.Params.Arguments = renameMode(r.Params.Arguments, m.arg, m.old, m.name)
			}
		}
		return next(ctx, method, req)
	}
}

// renameMode changes args.<arg>.mode from old to name. It returns any other args as they are.
func renameMode(args json.RawMessage, arg, old, name string) json.RawMessage {
	if !bytes.Contains(args, []byte(`"`+old+`"`)) {
		return args
	}
	var all, options map[string]json.RawMessage
	var mode string
	if json.Unmarshal(args, &all) != nil || json.Unmarshal(all[arg], &options) != nil ||
		json.Unmarshal(options["mode"], &mode) != nil || mode != old {
		return args
	}
	var err error
	if options["mode"], err = json.Marshal(name); err != nil {
		return args
	}
	if all[arg], err = json.Marshal(options); err != nil {
		return args
	}
	out, err := json.Marshal(all)
	if err != nil {
		return args
	}
	return out
}
