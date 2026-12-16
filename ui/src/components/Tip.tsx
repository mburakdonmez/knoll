import { useId, type ReactNode } from 'react'

/**
 * A tooltip that shows on hover and on keyboard focus. The text is also the
 * accessible description. `focusable={false}` when the child is a link or a
 * button: the tooltip then shows when that child has focus. Without a text
 * there is no tooltip and no tab stop.
 */
export function Tip({
  text,
  children,
  className,
  focusable = true,
}: {
  text: string
  children: ReactNode
  className?: string
  focusable?: boolean
}) {
  const id = useId()
  const cls = className ? `tip ${className}` : 'tip'
  if (!text) return <span className={cls}>{children}</span>
  return (
    <span className={cls} tabIndex={focusable ? 0 : undefined} aria-describedby={focusable ? id : undefined}>
      {children}
      <span role="tooltip" id={id} className="tip-text">
        {text}
      </span>
    </span>
  )
}
