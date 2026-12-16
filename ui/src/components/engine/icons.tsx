import type { RequirementKind } from '../../api/types'

function svg(size: number) {
  return {
    width: size,
    height: size,
    viewBox: '0 0 24 24',
    fill: 'none',
    stroke: 'currentColor',
    strokeWidth: 2,
    strokeLinecap: 'round' as const,
    strokeLinejoin: 'round' as const,
    'aria-hidden': true,
    focusable: false,
  }
}

/** Small icon for a requirement or resource kind. */
export function KindGlyph({ kind, size = 13 }: { kind: RequirementKind; size?: number }) {
  switch (kind) {
    case 'os':
      return (
        <svg {...svg(size)}>
          <rect x="3" y="4" width="18" height="13" rx="2" />
          <path d="M8 21h8M12 17v4" />
        </svg>
      )
    case 'arch':
      return (
        <svg {...svg(size)}>
          <path d="M12 3 3 8l9 5 9-5zM3 13l9 5 9-5" />
        </svg>
      )
    case 'cpu':
      return (
        <svg {...svg(size)}>
          <rect x="6" y="6" width="12" height="12" rx="1.5" />
          <path d="M9 2v4M15 2v4M9 18v4M15 18v4M2 9h4M2 15h4M18 9h4M18 15h4" />
        </svg>
      )
    case 'memory':
      return (
        <svg {...svg(size)}>
          <rect x="2" y="7" width="20" height="10" rx="1.5" />
          <path d="M6 17v3M10 17v3M14 17v3M18 17v3M6 11h2M11 11h2M16 11h2" />
        </svg>
      )
    case 'disk':
      return (
        <svg {...svg(size)}>
          <ellipse cx="12" cy="6" rx="8" ry="3" />
          <path d="M4 6v12c0 1.7 3.6 3 8 3s8-1.3 8-3V6M4 12c0 1.7 3.6 3 8 3s8-1.3 8-3" />
        </svg>
      )
    default:
      return (
        <svg {...svg(size)}>
          <path d="M12 3 4 6v6c0 4.5 3.4 8 8 9 4.6-1 8-4.5 8-9V6z" />
        </svg>
      )
  }
}

export function CheckGlyph({ size = 12 }: { size?: number }) {
  return (
    <svg {...svg(size)} strokeWidth={3}>
      <path d="m5 12 5 5 9-10" />
    </svg>
  )
}

export function CrossGlyph({ size = 12 }: { size?: number }) {
  return (
    <svg {...svg(size)} strokeWidth={2.5}>
      <path d="M6 6l12 12M18 6 6 18" />
    </svg>
  )
}

export function QuestionGlyph({ size = 12 }: { size?: number }) {
  return (
    <svg {...svg(size)} strokeWidth={2.5}>
      <path d="M9 9a3 3 0 1 1 4 2.8c-.7.3-1 .9-1 1.7V14M12 18h.01" />
    </svg>
  )
}

export function ChevronGlyph({ open, size = 16 }: { open: boolean; size?: number }) {
  return (
    <svg {...svg(size)}>
      <path d={open ? 'm6 15 6-6 6 6' : 'm6 9 6 6 6-6'} />
    </svg>
  )
}

export function GearGlyph({ size = 16 }: { size?: number }) {
  return (
    <svg {...svg(size)}>
      <circle cx="12" cy="12" r="3" />
      <path d="M19.4 15a1.7 1.7 0 0 0 .3 1.8l.1.1a2 2 0 1 1-2.8 2.8l-.1-.1a1.7 1.7 0 0 0-1.8-.3 1.7 1.7 0 0 0-1 1.5V21a2 2 0 0 1-4 0v-.1a1.7 1.7 0 0 0-1.1-1.5 1.7 1.7 0 0 0-1.8.3l-.1.1a2 2 0 1 1-2.8-2.8l.1-.1a1.7 1.7 0 0 0 .3-1.8 1.7 1.7 0 0 0-1.5-1H3a2 2 0 0 1 0-4h.1a1.7 1.7 0 0 0 1.5-1.1 1.7 1.7 0 0 0-.3-1.8l-.1-.1a2 2 0 1 1 2.8-2.8l.1.1a1.7 1.7 0 0 0 1.8.3H9a1.7 1.7 0 0 0 1-1.5V3a2 2 0 0 1 4 0v.1a1.7 1.7 0 0 0 1 1.5 1.7 1.7 0 0 0 1.8-.3l.1-.1a2 2 0 1 1 2.8 2.8l-.1.1a1.7 1.7 0 0 0-.3 1.8V9a1.7 1.7 0 0 0 1.5 1H21a2 2 0 0 1 0 4h-.1a1.7 1.7 0 0 0-1.5 1z" />
    </svg>
  )
}

export function RefreshGlyph({ size = 16 }: { size?: number }) {
  return (
    <svg {...svg(size)}>
      <path d="M21 12a9 9 0 1 1-2.6-6.4M21 3v6h-6" />
    </svg>
  )
}

export function ExternalGlyph({ size = 13 }: { size?: number }) {
  return (
    <svg {...svg(size)}>
      <path d="M14 4h6v6M20 4l-9 9M18 14v5a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h5" />
    </svg>
  )
}

export function CopyGlyph({ size = 14 }: { size?: number }) {
  return (
    <svg {...svg(size)}>
      <rect x="9" y="9" width="12" height="12" rx="2" />
      <path d="M5 15H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h10a1 1 0 0 1 1 1v1" />
    </svg>
  )
}

export function InfoGlyph({ size = 14 }: { size?: number }) {
  return (
    <svg {...svg(size)}>
      <circle cx="12" cy="12" r="9" />
      <path d="M12 11v5M12 8h.01" />
    </svg>
  )
}
