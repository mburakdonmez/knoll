import { Link } from 'wouter'
import type { Den } from '../api/types'
import { denHref } from '../lib/dens'

/** A plug: the glyph of forwarded ports. */
export function PlugIcon({ size = 12 }: { size?: number }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth={2.2}
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
      focusable="false"
    >
      <path d="M9 2v5M15 2v5M6 7h12v4a6 6 0 0 1-12 0zM12 17v5" />
    </svg>
  )
}

/** The count of enabled forwarded ports of a den, as a link to its Ports tab. Shows nothing without ports. */
export function PortsBadge({ nodeRef, den }: { nodeRef: string; den: Den }) {
  const { ports } = den
  if (!ports?.length) return null
  const title = `${ports.length === 1 ? 'Port' : 'Ports'} ${ports.join(', ')}`
  return (
    <Link href={denHref(nodeRef, den.id, 'ports')} className="badge port-badge" title={title}>
      <PlugIcon />
      {ports.length}{' '}
      <span className="sr-only">
        {ports.length === 1 ? 'forwarded port' : 'forwarded ports'} of {den.name}
      </span>
    </Link>
  )
}
