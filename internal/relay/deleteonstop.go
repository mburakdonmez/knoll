package relay

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/mburakdonmez/knoll/internal/authz"
	"github.com/mburakdonmez/knoll/internal/model"
)

// deleteOnStopAllowed checks the calls of node feature delete_on_stop before
// the proxy sends them: a create with delete_on_stop, PATCH of a den and
// POST restart need a node that has the feature (an older node would keep
// the den, or answer 404 or 405). Turning delete_on_stop on also needs
// delete on the den: a stop then deletes it. It answers and returns false
// when the call must not go on.
func deleteOnStopAllowed(w http.ResponseWriter, r *http.Request, acc access, n nodeRow, l *link, res authz.Resource, path string, creating bool) bool {
	parts := strings.Split(strings.Trim(path, "/"), "/") // api v1 dens {id} ...
	patch := r.Method == http.MethodPatch && len(parts) == 4 && parts[2] == "dens"
	restart := r.Method == http.MethodPost && len(parts) == 5 && parts[2] == "dens" && parts[4] == "restart"
	if restart {
		return nodeHasFeature(w, n, l, model.FeatureDeleteOnStop, "Restart")
	}
	if !creating && !patch {
		return true
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20+1))
	if err != nil || len(body) > 1<<20 {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "cannot read the request body")
		return false
	}
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	// A bad body must not pass the check (D1): the node decodes it with the same decoder.
	var on bool
	if creating {
		var req model.CreateDenRequest
		if err = model.DecodeJSON(bytes.NewReader(body), &req); err == nil && !req.DeleteOnStop {
			return true
		}
	} else {
		var req model.UpdateDenRequest
		if err = model.DecodeJSON(bytes.NewReader(body), &req); err == nil && req.DeleteOnStop == nil {
			return true
		}
		on = err == nil && *req.DeleteOnStop
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "invalid JSON body: "+err.Error())
		return false
	}
	if !nodeHasFeature(w, n, l, model.FeatureDeleteOnStop, "Delete when stopped") {
		return false
	}
	if on && !acc.can(res, model.ActionDelete) {
		writeError(w, http.StatusForbidden, model.ErrForbidden, "you may not delete this den, so you may not turn on Delete when stopped: a stop then deletes it")
		return false
	}
	return true
}

// stopDeleted reports whether the answer of a stop says that the node
// deleted the den (Den.Deleted).
func stopDeleted(body []byte) bool {
	var b struct {
		Deleted bool `json:"deleted"`
	}
	return json.Unmarshal(body, &b) == nil && b.Deleted
}
