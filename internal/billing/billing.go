// Package billing sells team seats with Stripe: one subscription per team
// with one per-seat monthly price, quantity = paid seats. The relay calls
// Checkout and Portal for the team owner and mounts HandleWebhook at
// POST /api/v1/billing/stripe/webhook. Webhooks write the result through
// Store.SetTeamBilling.
package billing

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/stripe/stripe-go/v87"
)

// Billing states written to Store.SetTeamBilling.
const (
	StatusNone     = "none"     // no subscription, or its first payment is not done
	StatusActive   = "active"   // paid limits apply
	StatusPastDue  = "past_due" // payment failed; paid limits for a grace period
	StatusCanceled = "canceled" // free limits apply
)

var (
	// ErrUnknownTeam is what a Store returns (wrapped) for a team that does
	// not exist. Webhooks for such a team are acknowledged and ignored.
	ErrUnknownTeam = errors.New("billing: unknown team")
	// ErrNoCustomer: the team never started a checkout, so it has no portal.
	ErrNoCustomer = errors.New("billing: team has no Stripe customer")
	// ErrInvalidSeats: a checkout needs at least one seat.
	ErrInvalidSeats = errors.New("billing: seats must be at least 1")
)

// Store keeps the billing state of a team on the relay.
type Store interface {
	TeamBilling(ctx context.Context, teamID string) (customerID, subscriptionID string, paidSeats int, status string, err error)
	SetTeamBilling(ctx context.Context, teamID string, paidSeats int, status, customerID, subscriptionID string) error
}

// Config holds the Stripe keys of a relay. Never log it.
type Config struct {
	SecretKey     string
	WebhookSecret string
	PriceID       string
	PublicURL     string // relay URL that browsers use; billing pages live under it
	APIBase       string // tests; default Stripe
}

// Provider is the billing API the relay uses.
type Provider interface {
	// Checkout returns the Stripe Checkout URL for seats. When the team has a
	// live subscription it sets the quantity instead and returns the billing page.
	Checkout(ctx context.Context, teamID, teamName, ownerEmail string, seats int) (string, error)
	// Portal returns a Stripe customer portal URL.
	Portal(ctx context.Context, teamID string) (string, error)
	// HandleWebhook verifies and applies a Stripe event.
	HandleWebhook(w http.ResponseWriter, r *http.Request)
}

const metaTeamID = "team_id"

type provider struct {
	sc            *stripe.Client
	store         Store
	priceID       string
	publicURL     string
	webhookSecret string
	log           *slog.Logger
}

// New returns a Stripe provider. It fails when a key or the public URL is missing.
func New(cfg Config, store Store) (Provider, error) {
	var missing []string
	if cfg.SecretKey == "" {
		missing = append(missing, "secret key")
	}
	if cfg.WebhookSecret == "" {
		missing = append(missing, "webhook secret")
	}
	if cfg.PriceID == "" {
		missing = append(missing, "price ID")
	}
	if cfg.PublicURL == "" {
		missing = append(missing, "public URL")
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("billing: missing Stripe %s", strings.Join(missing, ", "))
	}
	if store == nil {
		return nil, errors.New("billing: no store")
	}
	bc := &stripe.BackendConfig{
		LeveledLogger:   &stripe.LeveledLogger{Level: stripe.LevelNull},
		EnableTelemetry: stripe.Bool(false), // on by default, also the telemetry id in the user config folder
	}
	if cfg.APIBase != "" {
		bc.URL = stripe.String(strings.TrimRight(cfg.APIBase, "/"))
	}
	return &provider{
		sc:            stripe.NewClient(cfg.SecretKey, stripe.WithBackends(stripe.NewBackendsWithConfig(bc))),
		store:         store,
		priceID:       cfg.PriceID,
		publicURL:     strings.TrimRight(cfg.PublicURL, "/"),
		webhookSecret: cfg.WebhookSecret,
		log:           slog.Default().With("component", "billing"),
	}, nil
}

func (p *provider) billingURL(teamID, checkout string) string {
	u := p.publicURL + "/teams/" + url.PathEscape(teamID) + "/billing"
	if checkout != "" {
		u += "?checkout=" + checkout
	}
	return u
}

func (p *provider) Checkout(ctx context.Context, teamID, teamName, ownerEmail string, seats int) (string, error) {
	if seats < 1 {
		return "", ErrInvalidSeats
	}
	customerID, subID, paidSeats, status, err := p.store.TeamBilling(ctx, teamID)
	if err != nil {
		return "", err
	}
	if subID != "" {
		sub, err := p.fetchSubscription(ctx, subID)
		switch {
		case isNotFound(err):
		case err != nil:
			return "", fmt.Errorf("billing: get subscription: %w", err)
		default:
			if st, _ := p.state(sub); st == StatusActive || st == StatusPastDue {
				if err := p.setQuantity(ctx, sub, seats); err != nil {
					return "", err
				}
				if err := p.sync(ctx, sub.ID, teamID, nil); err != nil {
					return "", err
				}
				return p.billingURL(teamID, "updated"), nil
			}
		}
	}
	if customerID == "" {
		params := &stripe.CustomerCreateParams{Metadata: map[string]string{metaTeamID: teamID}}
		if ownerEmail != "" {
			params.Email = stripe.String(ownerEmail)
		}
		if teamName != "" {
			params.Name = stripe.String(teamName)
		}
		c, err := p.sc.V1Customers.Create(ctx, params)
		if err != nil {
			return "", fmt.Errorf("billing: create customer: %w", err)
		}
		customerID = c.ID
		if err := p.store.SetTeamBilling(ctx, teamID, paidSeats, status, customerID, subID); err != nil {
			return "", err
		}
	}
	s, err := p.sc.V1CheckoutSessions.Create(ctx, &stripe.CheckoutSessionCreateParams{
		Mode:              stripe.String(string(stripe.CheckoutSessionModeSubscription)),
		Customer:          stripe.String(customerID),
		ClientReferenceID: stripe.String(teamID),
		LineItems: []*stripe.CheckoutSessionCreateLineItemParams{{
			Price:    stripe.String(p.priceID),
			Quantity: stripe.Int64(int64(seats)),
		}},
		SuccessURL:       stripe.String(p.billingURL(teamID, "success")),
		CancelURL:        stripe.String(p.billingURL(teamID, "cancel")),
		Metadata:         map[string]string{metaTeamID: teamID},
		SubscriptionData: &stripe.CheckoutSessionCreateSubscriptionDataParams{Metadata: map[string]string{metaTeamID: teamID}},
	})
	if err != nil {
		return "", fmt.Errorf("billing: create checkout session: %w", err)
	}
	return s.URL, nil
}

// setQuantity sets the seat item of sub to seats. A subscription with one
// item on another price moves to the configured price.
func (p *provider) setQuantity(ctx context.Context, sub *stripe.Subscription, seats int) error {
	var item *stripe.SubscriptionItem
	var items []*stripe.SubscriptionItem
	if sub.Items != nil {
		items = sub.Items.Data
	}
	for _, it := range items {
		if it.Price != nil && it.Price.ID == p.priceID {
			item = it
			break
		}
	}
	params := &stripe.SubscriptionItemUpdateParams{
		Quantity:          stripe.Int64(int64(seats)),
		ProrationBehavior: stripe.String("always_invoice"),
	}
	if item == nil {
		if len(items) != 1 {
			return fmt.Errorf("billing: subscription %s has no item with the seat price", sub.ID)
		}
		item = items[0]
		params.Price = stripe.String(p.priceID)
	}
	if _, err := p.sc.V1SubscriptionItems.Update(ctx, item.ID, params); err != nil {
		return fmt.Errorf("billing: update seats: %w", err)
	}
	return nil
}

func (p *provider) Portal(ctx context.Context, teamID string) (string, error) {
	customerID, _, _, _, err := p.store.TeamBilling(ctx, teamID)
	if err != nil {
		return "", err
	}
	if customerID == "" {
		return "", ErrNoCustomer
	}
	s, err := p.sc.V1BillingPortalSessions.Create(ctx, &stripe.BillingPortalSessionCreateParams{
		Customer:  stripe.String(customerID),
		ReturnURL: stripe.String(p.billingURL(teamID, "")),
	})
	if err != nil {
		return "", fmt.Errorf("billing: create portal session: %w", err)
	}
	return s.URL, nil
}

func (p *provider) fetchSubscription(ctx context.Context, id string) (*stripe.Subscription, error) {
	params := &stripe.SubscriptionRetrieveParams{}
	params.AddExpand("customer")
	return p.sc.V1Subscriptions.Retrieve(ctx, id, params)
}

func isNotFound(err error) bool {
	var se *stripe.Error
	return errors.As(err, &se) && se.Code == stripe.ErrorCodeResourceMissing
}

// state maps a Stripe subscription to a billing status and paid seats.
func (p *provider) state(sub *stripe.Subscription) (string, int) {
	var status string
	switch sub.Status {
	case stripe.SubscriptionStatusActive, stripe.SubscriptionStatusTrialing:
		status = StatusActive
	case stripe.SubscriptionStatusPastDue, stripe.SubscriptionStatusUnpaid, stripe.SubscriptionStatusPaused:
		status = StatusPastDue
	case stripe.SubscriptionStatusCanceled, stripe.SubscriptionStatusIncompleteExpired:
		return StatusCanceled, 0
	default: // incomplete: the first payment is not done
		return StatusNone, 0
	}
	if sub.Items == nil {
		return status, 0
	}
	var seats, all int64
	found := false
	for _, it := range sub.Items.Data {
		all += it.Quantity
		if it.Price != nil && it.Price.ID == p.priceID {
			seats += it.Quantity
			found = true
		}
	}
	if !found {
		seats = all
	}
	return status, int(seats)
}

// rank orders states: a team keeps the subscription with the best state.
func rank(status string) int {
	switch status {
	case StatusActive:
		return 3
	case StatusPastDue:
		return 2
	case StatusNone:
		return 1
	}
	return 0
}
