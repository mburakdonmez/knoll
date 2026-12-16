import type { ReactNode } from 'react'

/** One line of text that is cut with "…" when it does not fit; the full text shows on hover. */
export function Ellipsis({ text, className, children }: { text: string; className?: string; children?: ReactNode }) {
  return (
    <span className={className ? `ellipsis ${className}` : 'ellipsis'} title={text}>
      {children ?? text}
    </span>
  )
}
