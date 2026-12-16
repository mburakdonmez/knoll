import type { ReactNode } from 'react'
import type { DenState } from '../api/types'
import { stateLabel } from '../lib/dens'

/**
 * A state chip. `label` replaces the state name (for example "Starting"),
 * `spin` shows a spinner instead of the dot, and `children` (a small icon
 * button) sit inside the chip after the label. `iconOnly` keeps the label for screen readers only.
 */
export function StateBadge({
  state,
  title,
  label,
  spin = false,
  iconOnly = false,
  children,
}: {
  state: DenState
  title?: string
  label?: string
  spin?: boolean
  iconOnly?: boolean
  children?: ReactNode
}) {
  const text = label ?? stateLabel(state)
  return (
    <span className={`badge state-${state}${children ? ' has-action' : ''}${iconOnly ? ' icon-only' : ''}`} title={title}>
      <span className={spin ? 'badge-spin' : 'badge-dot'} aria-hidden="true" />
      {iconOnly ? <span className="sr-only">{text}</span> : text}
      {children}
    </span>
  )
}

export function OnlineBadge({ online }: { online: boolean }) {
  return (
    <span className={`badge ${online ? 'state-running' : 'state-stopped'}`}>
      <span className="badge-dot" aria-hidden="true" />
      {online ? 'Online' : 'Offline'}
    </span>
  )
}
