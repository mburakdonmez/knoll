import { useState, type DragEvent } from 'react'
import { cleanPath, crumbs } from './paths'

interface PathBarProps {
  path: string
  /** Text of the path field while the user types; null shows the breadcrumb. */
  draft: string | null
  onDraft: (draft: string | null) => void
  onNavigate: (path: string) => void
  /** Drop of rows or files on a folder of the breadcrumb. */
  onDrop: (dir: string, e: DragEvent) => void
  canDrop: (e: DragEvent) => boolean
}

/** Breadcrumb of the current folder. A click on the free part, or Ctrl+L, opens a text field: Enter goes there. */
export function PathBar({ path, draft, onDraft: setDraft, onNavigate, onDrop, canDrop }: PathBarProps) {
  const [over, setOver] = useState<string | null>(null)

  if (draft !== null) {
    return (
      <form
        className="fb-pathbar editing"
        data-testid="fb-path-bar"
        onSubmit={(e) => {
          e.preventDefault()
          const next = draft.trim()
          setDraft(null)
          if (next) onNavigate(cleanPath(next.startsWith('/') ? next : `${path}/${next}`))
        }}
      >
        <input
          className="mono fb-path-input"
          data-testid="fb-path-input"
          aria-label="Path"
          value={draft}
          autoFocus
          spellCheck={false}
          autoComplete="off"
          onFocus={(e) => e.currentTarget.select()}
          onChange={(e) => setDraft(e.target.value)}
          onBlur={() => setDraft(null)}
          onKeyDown={(e) => {
            if (e.key === 'Escape') {
              e.preventDefault()
              e.stopPropagation()
              setDraft(null)
            }
          }}
        />
      </form>
    )
  }

  const parts = crumbs(path)
  return (
    <nav
      className="fb-pathbar"
      data-testid="fb-path-bar"
      aria-label="Folder path"
      onClick={(e) => {
        if (e.target instanceof Element && !e.target.closest('button')) setDraft(path)
      }}
    >
      <ol className="fb-crumbs">
        {parts.map((c, i) => (
          <li key={c.path}>
            {i > 1 && (
              <span className="fb-crumb-sep" aria-hidden="true">
                /
              </span>
            )}
            <button
              type="button"
              className={`fb-crumb${over === c.path ? ' fb-drop-target' : ''}`}
              data-path={c.path}
              aria-current={i === parts.length - 1 ? 'location' : undefined}
              onClick={() => onNavigate(c.path)}
              onDragOver={(e) => {
                if (!canDrop(e)) return
                e.preventDefault()
                e.stopPropagation()
                setOver(c.path)
              }}
              onDragLeave={() => setOver(null)}
              onDrop={(e) => {
                e.preventDefault()
                e.stopPropagation()
                setOver(null)
                onDrop(c.path, e)
              }}
            >
              {c.name}
            </button>
          </li>
        ))}
      </ol>
      <button type="button" className="btn ghost small fb-path-edit" aria-label="Type a path" title="Type a path (Ctrl+L)" onClick={() => setDraft(path)}>
        …
      </button>
    </nav>
  )
}
