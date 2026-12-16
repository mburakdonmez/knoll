import { Tip } from './Tip'

/** The tooltip of a den with delete_on_stop. */
export const TEMPORARY_TIP = 'Temporary: deleted with its files when it stops. Restart keeps it.'

/** "Temporary": the den has delete_on_stop. Shows nothing without it. */
export function TemporaryBadge({ on }: { on?: boolean }) {
  if (!on) return null
  return (
    <Tip text={TEMPORARY_TIP} className="temp-badge-tip">
      <span className="badge temp-badge">Temporary</span>
    </Tip>
  )
}
