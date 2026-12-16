import type { ReactNode } from 'react'
import type { AccessWho, EntranceKind } from '../../../api/entrances'

function Svg({ size = 14, children }: { size?: number; children: ReactNode }) {
  return (
    <svg
      width={size}
      height={size}
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth={2}
      strokeLinecap="round"
      strokeLinejoin="round"
      aria-hidden="true"
      focusable="false"
    >
      {children}
    </svg>
  )
}

const KIND_PATHS: Record<EntranceKind, ReactNode> = {
  // A laptop.
  machine: <path d="M4 5h16v10H4zM2 19h20" />,
  // A box.
  den: <path d="M3 7l9-4 9 4v10l-9 4-9-4zM3 7l9 4 9-4M12 11v10" />,
  // A globe.
  route: (
    <>
      <circle cx="12" cy="12" r="9" />
      <path d="M3 12h18M12 3a14 14 0 0 1 0 18M12 3a14 14 0 0 0 0 18" />
    </>
  ),
  // An antenna.
  relay_port: <path d="M12 12v9M8 21h8M8.5 8.5a5 5 0 0 1 7 0M5.6 5.6a9 9 0 0 1 12.8 0M12 12h.01" />,
  // A terminal prompt.
  connect: <path d="M4 5h16v14H4zM8 10l3 2-3 2M13 15h3" />,
}

export function KindIcon({ kind, size }: { kind: EntranceKind; size?: number }) {
  return <Svg size={size}>{KIND_PATHS[kind]}</Svg>
}

const WHO_PATHS: Record<AccessWho, ReactNode> = {
  // A lock.
  team: <path d="M6 11h12v10H6zM8 11V7a4 4 0 0 1 8 0v4" />,
  // Two people.
  users: <path d="M9 11a3 3 0 1 0 0-6 3 3 0 0 0 0 6zM3 20a6 6 0 0 1 12 0M16 5a3 3 0 0 1 0 6M18 14a6 6 0 0 1 3 6" />,
  // A chain link.
  link: <path d="M10 14a4 4 0 0 0 5.7 0l3-3a4 4 0 0 0-5.7-5.7l-1 1M14 10a4 4 0 0 0-5.7 0l-3 3a4 4 0 0 0 5.7 5.7l1-1" />,
  // A globe.
  public: KIND_PATHS.route,
}

export function WhoIcon({ who, size }: { who: AccessWho; size?: number }) {
  return <Svg size={size}>{WHO_PATHS[who]}</Svg>
}

/** A pin: the entrance stays after a restart. */
export function PinIcon({ size }: { size?: number }) {
  return (
    <Svg size={size}>
      <path d="M9 3h6l-1 6 4 4H6l4-4zM12 13v8" />
    </Svg>
  )
}

/** A clock: the entrance has an expiry. */
export function ClockIcon({ size }: { size?: number }) {
  return (
    <Svg size={size}>
      <circle cx="12" cy="12" r="9" />
      <path d="M12 7v5l3 2" />
    </Svg>
  )
}

/** A shield: an IP allow list. */
export function ShieldIcon({ size }: { size?: number }) {
  return (
    <Svg size={size}>
      <path d="M12 3l8 3v6c0 5-3.5 8-8 9-4.5-1-8-4-8-9V6z" />
    </Svg>
  )
}

/** A pencil: edit. */
export function EditIcon({ size }: { size?: number }) {
  return (
    <Svg size={size}>
      <path d="M4 20h4L19 9l-4-4L4 16zM14 6l4 4" />
    </Svg>
  )
}

export function CopyIcon({ size }: { size?: number }) {
  return (
    <Svg size={size}>
      <rect x="9" y="9" width="12" height="12" rx="2" />
      <path d="M5 15H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h10a1 1 0 0 1 1 1v1" />
    </Svg>
  )
}
