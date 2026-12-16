import { useState } from 'react'
import { useSearch } from 'wouter'
import type { BillingInfo, PlanCatalog } from '../../api/types'
import { ErrorNote } from '../../components/ErrorNote'
import { Meter } from '../../components/Usage'
import { usePoll } from '../../hooks/usePoll'
import { planName } from '../../lib/nodes'
import { freeLimits, freeSeatsText, limitsForSeats, limitsText, monthlyTotal, seatText, usd } from '../../lib/seats'
import type { PanelProps } from './TeamPage'
import { useApp } from '../../app-context'
import { openExternal } from '../../lib/openExternal'

const BANNERS: Record<string, { cls: string; text: string }> = {
  success: { cls: 'callout ok', text: 'Thank you. The payment went through. The new limits apply as soon as Stripe confirms it, in a few seconds.' },
  updated: { cls: 'callout ok', text: 'The number of seats changed. The new limits apply in a few seconds.' },
  cancel: { cls: 'callout', text: 'Checkout canceled. Nothing changed.' },
}

export function BillingPanel({ relay, team }: PanelProps) {
  const key = `${relay.prefix}:${team.id}`
  const billing = usePoll(() => relay.billing(team.id), 0, `billing:${key}`)
  const info = usePoll(() => relay.info(), 0, `relay-info:${relay.prefix}`)
  const checkout = new URLSearchParams(useSearch()).get('checkout') ?? ''
  const banner = BANNERS[checkout]
  const b = billing.data
  const c = info.data?.plans

  return (
    <div className="stack">
      {banner && (
        <div className={banner.cls} role="status">
          {banner.text}
        </div>
      )}
      <ErrorNote error={billing.error ?? info.error} onRetry={billing.reload} />
      {(billing.loading || info.loading) && <p className="muted">Loading the plan…</p>}
      {b && c && <Plans b={b} c={c} panel={{ relay, team }} onChanged={billing.reload} />}
    </div>
  )
}

interface PlansProps {
  b: BillingInfo
  c: PlanCatalog
  panel: Pick<PanelProps, 'relay' | 'team'>
  onChanged: () => void
}

function Plans({ b, c, panel: { relay, team }, onChanged }: PlansProps) {
  const paid = b.plan.paid_seats
  const [seats, setSeats] = useState(Math.max(1, paid))
  const [busy, setBusy] = useState<'checkout' | 'portal' | null>(null)
  const [error, setError] = useState<unknown>(null)
  const price = b.seat_price_usd || c.seat_price_usd
  const next = limitsForSeats(c, seats)
  const over = (['members', 'nodes', 'dens'] as const).filter((k) => b.usage[k] > next[k])
  const checkoutOn = c.billing && b.enabled
  const firstSeats = paid === 0 ? freeSeatsText(c) : ''

  const { client } = useApp()
  const go = async (kind: 'checkout' | 'portal') => {
    setBusy(kind)
    setError(null)
    try {
      const { url } = kind === 'checkout' ? await relay.checkout(team.id, seats) : await relay.portal(team.id)
      // On a local hub the UI runs in the desktop app: Stripe opens in the browser.
      if (relay.profile !== undefined) {
        await openExternal(client, url)
        setBusy(null)
        onChanged()
      } else window.location.assign(url)
    } catch (err) {
      setError(err)
      setBusy(null)
    }
  }

  return (
    <>
      <section className="card usage" aria-label="Usage">
        <div>
          <h2 className="h3">{planName(b.plan)}</h2>
          <p className="muted small">
            {b.plan.name === 'paid'
              ? `${b.plan.effective_seats} seats in use: ${paid} paid + ${c.free_seats} free.`
              : `Free limits: ${limitsText(freeLimits(c))}.`}
          </p>
        </div>
        <Meter label="Members" used={b.usage.members} max={b.plan.max_members} />
        <Meter label="Nodes" used={b.usage.nodes} max={b.plan.max_nodes} />
        <Meter label="Dens" used={b.usage.dens} max={b.plan.max_dens} />
      </section>

      {b.plan.billing_status === 'past_due' && (
        <div className="callout warn" role="alert">
          The last payment failed. The paid limits stay for 7 days. Then the free limits apply. Update the payment method
          under Manage billing.
        </div>
      )}
      {b.plan.billing_status === 'canceled' && (
        <div className="callout" role="note">
          The subscription is canceled. The free limits apply. Nothing is deleted: new creates are refused while the team is
          over a limit.
        </div>
      )}

      <section className="card stack plan-card" aria-label="Seats">
        <h2 className="h3">{paid > 0 ? 'Change seats' : 'Upgrade with seats'}</h2>
        <p>
          <strong>{seatText(c)}</strong>
          {firstSeats && (
            <>
              ; <strong>{firstSeats}</strong>
            </>
          )}
          . {usd(price)} per seat per {b.interval || 'month'}.
        </p>
        <div className="seat-picker">
          <label className="field">
            <span className="label">Paid seats</span>
            <span className="stepper-input">
              <button type="button" className="btn small" aria-label="One seat less" disabled={seats <= 1} onClick={() => setSeats(seats - 1)}>
                −
              </button>
              <input
                type="number"
                min={1}
                max={1000}
                value={seats}
                onChange={(e) => setSeats(Math.max(1, Math.min(1000, Math.floor(Number(e.target.value) || 1))))}
                aria-describedby="seat-total"
              />
              <button type="button" className="btn small" aria-label="One seat more" disabled={seats >= 1000} onClick={() => setSeats(seats + 1)}>
                +
              </button>
            </span>
          </label>
          <dl className="facts" id="seat-total" aria-live="polite">
            <div>
              <dt>Total</dt>
              <dd>
                <strong>
                  {usd(price)} × {seats} = {usd(monthlyTotal({ ...c, seat_price_usd: price }, seats))}
                </strong>{' '}
                / {b.interval || 'month'}
              </dd>
            </div>
            <div>
              <dt>Seats with the free ones</dt>
              <dd>
                {seats} + {c.free_seats} = {seats + c.free_seats}
              </dd>
            </div>
            <div>
              <dt>New limits</dt>
              <dd>{limitsText(next)}</dd>
            </div>
          </dl>
        </div>
        {over.length > 0 && (
          <div className="callout warn" role="note">
            The team uses more {over.join(' and ')} than {seats} {seats === 1 ? 'seat allows' : 'seats allow'}. Nothing is
            deleted, but new {over.join(' and ')} are refused until the team is under the limit.
          </div>
        )}
        <ErrorNote error={error} />
        {!b.can_manage ? (
          <p className="muted small">Only the team owner changes the plan.</p>
        ) : !checkoutOn ? (
          <p className="muted small">Checkout is not set up on this relay. Ask the relay operator.</p>
        ) : (
          <div className="actions start">
            <button
              type="button"
              className="btn primary"
              disabled={busy !== null || (paid > 0 && seats === paid)}
              onClick={() => void go('checkout')}
            >
              {busy === 'checkout' ? 'Opening…' : paid > 0 ? `Change to ${seats} ${seats === 1 ? 'seat' : 'seats'}` : 'Checkout'}
            </button>
            {b.plan.billing_status !== 'none' && (
              <button type="button" className="btn" disabled={busy !== null} onClick={() => void go('portal')}>
                {busy === 'portal' ? 'Opening…' : 'Manage billing'}
              </button>
            )}
          </div>
        )}
      </section>
    </>
  )
}
