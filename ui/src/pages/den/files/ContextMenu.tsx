import { useEffect, useRef, type KeyboardEvent, type ReactNode } from 'react'

export interface MenuAction {
  label: string
  icon: ReactNode
  /** Key hint, for example "F2". */
  keys?: string
  danger?: boolean
  run: () => void
}

interface ContextMenuProps {
  x: number
  y: number
  actions: MenuAction[]
  onClose: () => void
}

/** Menu at the pointer. Closes on Escape, on a click outside and on scroll. */
export function ContextMenu({ x, y, actions, onClose }: ContextMenuProps) {
  const ref = useRef<HTMLDivElement>(null)

  useEffect(() => {
    ref.current?.querySelector<HTMLButtonElement>('button')?.focus()
    const onDown = (e: MouseEvent) => {
      if (!ref.current?.contains(e.target as Node)) onClose()
    }
    window.addEventListener('mousedown', onDown)
    window.addEventListener('scroll', onClose, true)
    window.addEventListener('resize', onClose)
    return () => {
      window.removeEventListener('mousedown', onDown)
      window.removeEventListener('scroll', onClose, true)
      window.removeEventListener('resize', onClose)
    }
  }, [onClose])

  const onKey = (e: KeyboardEvent) => {
    const items = Array.from(ref.current?.querySelectorAll<HTMLButtonElement>('button') ?? [])
    const i = items.indexOf(document.activeElement as HTMLButtonElement)
    if (e.key === 'Escape') onClose()
    else if (e.key === 'ArrowDown') items[(i + 1) % items.length]?.focus()
    else if (e.key === 'ArrowUp') items[(i - 1 + items.length) % items.length]?.focus()
    else return
    e.preventDefault()
    e.stopPropagation()
  }

  // Keep the menu inside the window.
  const left = Math.max(4, Math.min(x, window.innerWidth - 230))
  const top = Math.max(4, Math.min(y, window.innerHeight - actions.length * 34 - 16))
  return (
    <div ref={ref} className="fb-menu" role="menu" aria-label="File actions" style={{ left, top }} onKeyDown={onKey}>
      {actions.map((a) => (
        <button
          key={a.label}
          type="button"
          role="menuitem"
          className={a.danger ? 'fb-menu-item danger-text' : 'fb-menu-item'}
          onClick={() => {
            onClose()
            a.run()
          }}
        >
          {a.icon}
          <span>{a.label}</span>
          {a.keys && <kbd className="fb-keys">{a.keys}</kbd>}
        </button>
      ))}
    </div>
  )
}
