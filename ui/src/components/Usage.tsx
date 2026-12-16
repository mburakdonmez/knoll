import { Link } from 'wouter'
import type { TeamPlan, TeamUsage } from '../api/types'
import { planName } from '../lib/nodes'
import { plansOn } from '../lib/seats'

/** The usage of a team. With plans on: against the plan limits. With plans off: plain counts. */
export function UsageCard({ plan, usage, planHref }: { plan: TeamPlan; usage: TeamUsage; planHref?: string }) {
  const on = plansOn({ plan })
  return (
    <section className="card usage" aria-label={on ? 'Plan usage' : 'Usage'}>
      <div>
        <h2 className="h3">{on ? planName(plan) : 'Usage'}</h2>
        {on && planHref && (
          <Link href={planHref} className="small">
            Plan and billing
          </Link>
        )}
      </div>
      <Meter label="Members" used={usage.members} max={on ? plan.max_members : 0} />
      <Meter label="Nodes" used={usage.nodes} max={on ? plan.max_nodes : 0} />
      <Meter label="Dens" used={usage.dens} max={on ? plan.max_dens : 0} />
    </section>
  )
}

/** A count against a limit. Without a limit (max 0): only the count. */
export function Meter({ label, used, max }: { label: string; used: number; max: number }) {
  const pct = max > 0 ? Math.min(100, Math.round((used / max) * 100)) : 0
  const full = max > 0 && used >= max
  return (
    <div className="meter-wrap">
      <div className="meter-label">
        <span>{label}</span>
        <span className={full ? 'danger-text' : 'muted'}>{max > 0 ? `${used} / ${max}` : used}</span>
      </div>
      {max > 0 && (
        <div
          className={full ? 'meter full' : 'meter'}
          role="meter"
          aria-label={label}
          aria-valuemin={0}
          aria-valuemax={max}
          aria-valuenow={used}
        >
          <span style={{ width: `${pct}%` }} />
        </div>
      )}
    </div>
  )
}
