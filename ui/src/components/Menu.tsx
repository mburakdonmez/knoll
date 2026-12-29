import { useEffect, useRef, useState, type ReactNode } from 'react'

interface MenuProps {
  /** Content of the button that opens the menu. */
  label: ReactNode
  /** Accessible name of the button. */
  ariaLabel: string
  children: (close: () => void) => ReactNode
  className?: string
  defaultOpen?: boolean
}

/** Drop-down on <details>: no focus trap, closes on outside click and Escape. */
export function Menu({ label, ariaLabel, children, className, defaultOpen = false }: MenuProps) {
  const ref = useRef<HTMLDetailsElement>(null)
  const [open, setOpen] = useState(defaultOpen)
  const close = () => setOpen(false)

  useEffect(() => {
    const onDown = (e: MouseEvent) => {
      if (ref.current?.open && !ref.current.contains(e.target as Node)) setOpen(false)
    }
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && ref.current?.open) {
        setOpen(false)
        ref.current.querySelector('summary')?.focus()
      }
    }
    document.addEventListener('mousedown', onDown)
    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('mousedown', onDown)
      document.removeEventListener('keydown', onKey)
    }
  }, [])

  return (
    <details ref={ref} open={open} onToggle={(e) => setOpen(e.currentTarget.open)} className={`menu ${className ?? ''}`}>
      <summary className="btn small menu-button" aria-label={ariaLabel}>
        {label}
        <span aria-hidden="true" className="menu-caret">
          ▾
        </span>
      </summary>
      <div className="menu-panel">{children(close)}</div>
    </details>
  )
}
