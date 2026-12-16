package relay

import (
	"context"

	"github.com/mburakdonmez/knoll/internal/billing"
	"github.com/mburakdonmez/knoll/internal/model"
)

// planFor computes a team's limits (docs/ARCHITECTURE.md, Plans). Paid
// seats count while the subscription is active, and for PastDueGrace after
// it went past due.
func (rl *Relay) planFor(t teamRow) model.TeamPlan {
	p := model.TeamPlan{PaidSeats: t.PaidSeats, BillingStatus: t.BillingStatus}
	if p.BillingStatus == "" {
		p.BillingStatus = billing.StatusNone
	}
	c := rl.cfg
	if !c.Plans {
		p.Name = model.PlanUnlimited
		return p
	}
	if s := rl.effectivePaidSeats(t); s > 0 {
		e := s + c.FreeSeats
		p.Name = "paid"
		p.EffectiveSeats = e
		p.MaxMembers, p.MaxNodes, p.MaxDens = e*c.SeatMembers, e*c.SeatNodes, e*c.SeatDens
		return p
	}
	p.Name = "free"
	p.MaxMembers, p.MaxNodes, p.MaxDens = c.FreeMembers, c.FreeNodes, c.FreeDens
	return p
}

func (rl *Relay) effectivePaidSeats(t teamRow) int {
	switch t.BillingStatus {
	case billing.StatusActive:
		return t.PaidSeats
	case billing.StatusPastDue:
		if rl.cfg.Now().Sub(t.BillingSince) < PastDueGrace {
			return t.PaidSeats
		}
	}
	return 0
}

func (rl *Relay) usage(ctx context.Context, teamID string) (model.TeamUsage, error) {
	var u model.TeamUsage
	var err error
	if u.Members, err = rl.store.countMembers(ctx, rl.store.db, teamID); err != nil {
		return u, err
	}
	if u.Nodes, err = rl.store.countNodes(ctx, rl.store.db, teamID); err != nil {
		return u, err
	}
	u.Dens, err = rl.store.countDens(ctx, teamID)
	return u, err
}

// teamView is the API shape of a team for a caller with role.
func (rl *Relay) teamView(ctx context.Context, t teamRow, role model.Role) (model.Team, error) {
	u, err := rl.usage(ctx, t.ID)
	if err != nil {
		return model.Team{}, err
	}
	return model.Team{
		ID: t.ID, Slug: t.Slug, Name: t.Name, Role: role, Plan: rl.planFor(t), Usage: u,
		Settings: settingsOrDefault(t.Settings), CreatedAt: t.CreatedAt,
	}, nil
}
