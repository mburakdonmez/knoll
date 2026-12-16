import type { ActivityGroup } from '../../../api/types'
import { GROUP_LABELS } from './format'

const PATHS: Record<ActivityGroup, string> = {
  lifecycle: 'M12 3v8M6.3 7.3a8 8 0 1 0 11.4 0',
  commands: 'm5 8 4 4-4 4M12 17h7',
  files: 'M6 3h8l4 4v14H6zM14 3v4h4',
  ports: 'M8 7h8M8 17h8M4 12h16',
  display: 'M2 4h20v13H2zM8 21h8M12 17v4',
  secrets: 'M7 15a4 4 0 1 1 3-6.7L21 8v4h-3v3h-3v-3l-3.5.3A4 4 0 0 1 7 15z',
  input: 'M3 7h18v10H3zM7 11h1M11 11h1M15 11h1M8 14h8',
  log: 'M5 4h14v16H5zM9 9h6M9 13h6',
}

/** The icon of an activity group, with the group name as its label. */
export function GroupIcon({ group, size = 15 }: { group: ActivityGroup; size?: number }) {
  return (
    <svg
      className={`activity-icon g-${group}`}
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth={2}
      strokeLinecap="round"
      strokeLinejoin="round"
      role="img"
      aria-label={GROUP_LABELS[group] ?? group}
      focusable={false}
    >
      <path d={PATHS[group] ?? PATHS.log} />
    </svg>
  )
}
