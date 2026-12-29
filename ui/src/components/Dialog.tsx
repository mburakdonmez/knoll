import { useEffect, useId, useRef, type ReactNode } from 'react'

interface DialogProps {
  open: boolean
  title: string
  onClose: () => void
  children: ReactNode
  wide?: boolean
}

/** Modal dialog on the native <dialog> element: focus trap, Escape and backdrop come from the browser. */
export function Dialog({ open, title, onClose, children, wide }: DialogProps) {
  const ref = useRef<HTMLDialogElement>(null)
  const titleId = useId()

  useEffect(() => {
    const el = ref.current
    if (!el) return
    // An open modal dialog in a hidden tab does not show, but it takes the clicks of the page. So the element closes with
    // its tab and opens again with it. The dialog keeps its content and its question.
    const panel = el.closest<HTMLElement>('[role="tabpanel"]')
    const update = () => {
      const show = open && !panel?.hidden
      // Old webviews and test DOMs lack showModal: fall back to a non-modal open dialog.
      if (show && !el.open) {
        if (typeof el.showModal === 'function') el.showModal()
        else el.setAttribute('open', '')
      }
      if (!show && el.open) {
        if (typeof el.close === 'function') el.close()
        else el.removeAttribute('open')
      }
    }
    update()
    if (!open || !panel) return
    const watch = new MutationObserver(update)
    watch.observe(panel, { attributeFilter: ['hidden'] })
    return () => watch.disconnect()
  }, [open])

  return (
    <dialog
      ref={ref}
      className={wide ? 'dialog wide' : 'dialog'}
      aria-labelledby={titleId}
      onCancel={(e) => {
        e.preventDefault()
        onClose()
      }}
      onClick={(e) => {
        if (e.target === ref.current) onClose()
      }}
    >
      {open && (
        <div className="dialog-body">
          <header className="dialog-head">
            <h2 id={titleId}>{title}</h2>
            <button type="button" className="btn ghost icon" aria-label="Close" onClick={onClose}>
              ×
            </button>
          </header>
          {children}
        </div>
      )}
    </dialog>
  )
}
