# Plans and billing

Plans limit the members, nodes and dens of a team. Plans apply only on a relay that runs with `--plans on`, for example a hosted relay. On a self-hosted relay, plans are off by default, and every team is unlimited.

## Self-hosted relays

With `--plans off` (the default), every team has the plan `unlimited`. There is no billing, and every feature works. You do not need Stripe. The UI, the CLI and the MCP tools then show no plan, seat, limit or billing text: no **Plan** tab, no limits in the usage meters, no plan on the Relays page.

## Plans of a hosted relay

The default limits:

| Plan | Limits per team |
|---|---|
| Free | 2 members, 3 nodes, 5 dens |
| Paid | $5 per seat per month. One seat gives 1 member, 10 nodes and 100 dens. |

Seats are pooled in a team. The first purchase also turns the 2 free seats into full seats. So with S paid seats, a team has S + 2 seats:

| Paid seats | Seats | Members | Nodes | Dens | Price per month |
|---|---|---|---|---|---|
| 0 | free plan | 2 | 3 | 5 | $0 |
| 1 | 3 | 3 | 30 | 300 | $5 |
| 3 | 5 | 5 | 50 | 500 | $15 |
| 10 | 12 | 12 | 120 | 1200 | $50 |


Rules of the limits:

- Pending invites count as members.
- A request past a limit fails with HTTP 403 and the code `quota_exceeded`.
- When a plan gets smaller, Knoll deletes nothing. New members, nodes and dens are refused until the team is under the limit.
- A user can own 1 free team. Paid teams do not count. To create one more team, upgrade a free team first.

The Nodes page shows the usage meters of the team. The **Plan** tab of the team shows the meters and lets the owner change the number of seats.

```sh
knoll billing show                  # plan, limits, usage, billing state
knoll billing checkout --seats 3    # owner: prints the Stripe Checkout link
knoll billing portal                # owner: invoices, payment method, cancel
```

If a payment fails, the team keeps its paid limits for 7 days. Then the free limits apply.

## Set up plans and Stripe (operators)

These steps are for the operator of a relay that sells seats. The full list of variables is in [Self-hosting](self-hosting.md#teams-plans-and-billing).

1. Turn plans on with `KNOLL_PLANS=on`.
2. Optional: change the limits and the price with `KNOLL_FREE_MEMBERS`, `KNOLL_FREE_NODES`, `KNOLL_FREE_DENS`, `KNOLL_FREE_SEATS`, `KNOLL_SEAT_MEMBERS`, `KNOLL_SEAT_NODES`, `KNOLL_SEAT_DENS`, `KNOLL_SEAT_PRICE_USD` and `KNOLL_FREE_TEAMS_PER_USER`.
3. In Stripe, make one recurring monthly price for one seat.
4. In Stripe, add the webhook endpoint `https://<your relay>/api/v1/billing/stripe/webhook` with these events: `checkout.session.completed`, `customer.subscription.created`, `customer.subscription.updated`, `customer.subscription.deleted`, `invoice.payment_failed`.
5. Set `KNOLL_STRIPE_SECRET_KEY`, `KNOLL_STRIPE_WEBHOOK_SECRET` and `KNOLL_STRIPE_PRICE_ID`.
6. Set `KNOLL_PUBLIC_URL`. Stripe sends the owner back to this address after the checkout.

Billing is on only when plans are on and all three Stripe variables are set. Knoll reads the Stripe keys only from the environment, never from flags.

How billing works:

- Each team has one Stripe subscription with one price. The quantity is the number of paid seats.
- When a team already has a subscription, a seat change updates the quantity. It does not start a new checkout.
- Webhook events set the paid seats and the billing state of the team. The relay checks the signature of each event.
