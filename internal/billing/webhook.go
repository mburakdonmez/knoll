package billing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/stripe/stripe-go/v87"
	"github.com/stripe/stripe-go/v87/webhook"
)

const maxWebhookBody = 1 << 20

func (p *provider) HandleWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	payload, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxWebhookBody))
	if err != nil {
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	// The account's API version can differ from the SDK's; events are parsed field by field.
	ev, err := webhook.ConstructEventWithOptions(payload, r.Header.Get("Stripe-Signature"), p.webhookSecret,
		webhook.ConstructEventOptions{IgnoreAPIVersionMismatch: true})
	if err != nil {
		p.log.Warn("stripe webhook rejected", "err", err)
		http.Error(w, "bad signature", http.StatusBadRequest)
		return
	}
	if err := p.apply(r.Context(), ev); err != nil {
		// 500 makes Stripe deliver the event again later.
		p.log.Error("stripe webhook failed", "event", ev.ID, "type", ev.Type, "err", err)
		http.Error(w, "event not applied", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
}

// apply handles an event. Every event re-reads the subscription from Stripe,
// so replays and out-of-order deliveries write the current state.
func (p *provider) apply(ctx context.Context, ev stripe.Event) error {
	if ev.Data == nil {
		return nil
	}
	raw := ev.Data.Raw
	switch ev.Type {
	case stripe.EventTypeCheckoutSessionCompleted:
		var s stripe.CheckoutSession
		if err := json.Unmarshal(raw, &s); err != nil {
			return fmt.Errorf("decode checkout session: %w", err)
		}
		if s.Mode != stripe.CheckoutSessionModeSubscription || s.Subscription == nil || s.Subscription.ID == "" {
			return nil
		}
		team := s.Metadata[metaTeamID]
		if team == "" {
			team = s.ClientReferenceID
		}
		return p.sync(ctx, s.Subscription.ID, team, nil)
	case stripe.EventTypeCustomerSubscriptionCreated, stripe.EventTypeCustomerSubscriptionUpdated,
		stripe.EventTypeCustomerSubscriptionDeleted:
		var s stripe.Subscription
		if err := json.Unmarshal(raw, &s); err != nil {
			return fmt.Errorf("decode subscription: %w", err)
		}
		if s.ID == "" {
			return nil
		}
		return p.sync(ctx, s.ID, "", &s)
	case stripe.EventTypeInvoicePaymentFailed:
		var inv invoiceRefs
		if err := json.Unmarshal(raw, &inv); err != nil {
			return fmt.Errorf("decode invoice: %w", err)
		}
		subID := idOf(inv.Subscription)
		if subID == "" && inv.Parent != nil && inv.Parent.SubscriptionDetails != nil {
			subID = idOf(inv.Parent.SubscriptionDetails.Subscription)
		}
		if subID == "" {
			return nil
		}
		return p.sync(ctx, subID, "", nil)
	}
	return nil
}

// invoiceRefs reads the subscription of an invoice in old (top-level) and
// new (parent.subscription_details) API versions.
type invoiceRefs struct {
	Subscription json.RawMessage `json:"subscription"`
	Parent       *struct {
		SubscriptionDetails *struct {
			Subscription json.RawMessage `json:"subscription"`
		} `json:"subscription_details"`
	} `json:"parent"`
}

// idOf reads an expandable field: an ID string or an object with "id".
func idOf(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var id string
	if json.Unmarshal(raw, &id) == nil {
		return id
	}
	var obj struct {
		ID string `json:"id"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		return obj.ID
	}
	return ""
}

// sync writes the current Stripe state of subscription subID to its team.
// fallback is the event's copy, used when Stripe no longer has the subscription.
func (p *provider) sync(ctx context.Context, subID, teamHint string, fallback *stripe.Subscription) error {
	sub, err := p.fetchSubscription(ctx, subID)
	if err != nil {
		if !isNotFound(err) {
			return fmt.Errorf("get subscription %s: %w", subID, err)
		}
		if fallback == nil {
			p.log.Warn("stripe subscription not found", "subscription", subID)
			return nil
		}
		sub = fallback
	}
	team := sub.Metadata[metaTeamID]
	if team == "" {
		team = teamHint
	}
	if team == "" && sub.Customer != nil {
		team = sub.Customer.Metadata[metaTeamID]
	}
	if team == "" {
		p.log.Warn("stripe subscription without team", "subscription", sub.ID)
		return nil
	}
	curCustomer, curSub, curSeats, curStatus, err := p.store.TeamBilling(ctx, team)
	if errors.Is(err, ErrUnknownTeam) {
		p.log.Warn("stripe subscription for unknown team", "subscription", sub.ID, "team", team)
		return nil
	}
	if err != nil {
		return err
	}
	status, seats := p.state(sub)
	if curSub != "" && curSub != sub.ID {
		keep, err := p.keepCurrent(ctx, curSub, sub, status)
		if err != nil || keep {
			return err
		}
	}
	customer := curCustomer
	if sub.Customer != nil && sub.Customer.ID != "" {
		customer = sub.Customer.ID
	}
	if customer == curCustomer && sub.ID == curSub && seats == curSeats && status == curStatus {
		return nil
	}
	return p.store.SetTeamBilling(ctx, team, seats, status, customer, sub.ID)
}

// keepCurrent decides between the team's stored subscription and another
// one: the better state wins, then the newer subscription.
func (p *provider) keepCurrent(ctx context.Context, curID string, other *stripe.Subscription, otherStatus string) (bool, error) {
	cur, err := p.fetchSubscription(ctx, curID)
	if isNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("get subscription %s: %w", curID, err)
	}
	curStatus, _ := p.state(cur)
	if r, o := rank(curStatus), rank(otherStatus); r != o {
		return r > o, nil
	}
	return cur.Created >= other.Created, nil
}
