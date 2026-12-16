package relay

import (
	"errors"
	"net/http"

	"github.com/mburakdonmez/knoll/internal/billing"
	"github.com/mburakdonmez/knoll/internal/model"
)

func (rl *Relay) handleBilling(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	if tc.Role == model.RoleViewer {
		writeError(w, http.StatusForbidden, model.ErrForbidden, "viewers cannot see the team's billing")
		return
	}
	u, err := rl.usage(r.Context(), tc.Team.ID)
	if err != nil {
		rl.internal(w, err)
		return
	}
	writeJSON(w, http.StatusOK, model.BillingInfo{
		Enabled: rl.billing != nil, SeatPriceUSD: rl.cfg.SeatPriceUSD, Interval: "month",
		Plan: rl.planFor(tc.Team), Usage: u, CanManage: tc.Role == model.RoleOwner,
	})
}

func (rl *Relay) billingOff(w http.ResponseWriter) bool {
	if rl.billing == nil {
		writeError(w, http.StatusNotFound, model.ErrNotFound, "billing is off on this relay")
		return true
	}
	return false
}

func (rl *Relay) handleCheckout(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	if rl.billingOff(w) {
		return
	}
	var req model.CheckoutRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Seats < 1 || req.Seats > 10000 {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, "seats must be 1-10000")
		return
	}
	// One checkout per team at a time: a team without a Stripe customer
	// would otherwise get two.
	mu := rl.teamLock("billing:" + tc.Team.ID)
	mu.Lock()
	u, err := rl.billing.Checkout(r.Context(), tc.Team.ID, tc.Team.Name, tc.user.Email, req.Seats)
	mu.Unlock()
	if errors.Is(err, billing.ErrInvalidSeats) {
		writeError(w, http.StatusBadRequest, model.ErrBadRequest, err.Error())
		return
	}
	if err != nil {
		rl.log.Error("billing checkout", "team", tc.Team.ID, "err", err)
		writeError(w, http.StatusBadGateway, model.ErrUnavailable, "the payment provider did not answer, try again")
		return
	}
	writeJSON(w, http.StatusOK, model.URLResponse{URL: u})
}

func (rl *Relay) handlePortal(w http.ResponseWriter, r *http.Request, tc *teamCaller) {
	if rl.billingOff(w) {
		return
	}
	u, err := rl.billing.Portal(r.Context(), tc.Team.ID)
	if errors.Is(err, billing.ErrNoCustomer) {
		writeError(w, http.StatusConflict, model.ErrConflict, "this team has no subscription yet")
		return
	}
	if err != nil {
		rl.log.Error("billing portal", "team", tc.Team.ID, "err", err)
		writeError(w, http.StatusBadGateway, model.ErrUnavailable, "the payment provider did not answer, try again")
		return
	}
	writeJSON(w, http.StatusOK, model.URLResponse{URL: u})
}

func (rl *Relay) handleWebhook(w http.ResponseWriter, r *http.Request) {
	if rl.billingOff(w) {
		return
	}
	rl.billing.HandleWebhook(w, r)
}
