import { useEffect, useState, type ReactNode } from 'react'

/** Copies `text` to the clipboard and says "Copied" for 2 s. With `icon`, the button shows only the icon. */
export function CopyButton({
  text,
  label = 'Copy',
  className = 'btn small',
  icon,
}: {
  text: string
  label?: string
  className?: string
  icon?: ReactNode
}) {
  const [state, setState] = useState<'idle' | 'copied' | 'failed'>('idle')

  useEffect(() => {
    if (state === 'idle') return
    const t = window.setTimeout(() => setState('idle'), 2000)
    return () => window.clearTimeout(t)
  }, [state])

  const said = state === 'copied' ? 'Copied' : state === 'failed' ? 'Select and copy' : label
  return (
    <button
      type="button"
      className={className}
      aria-label={icon ? label : state === 'idle' ? label : undefined}
      title={icon ? said : undefined}
      onClick={() => {
        if (!navigator.clipboard) {
          setState('failed')
          return
        }
        navigator.clipboard.writeText(text).then(
          () => setState('copied'),
          () => setState('failed'),
        )
      }}
    >
      {icon}
      <span className={icon ? 'sr-only' : undefined} aria-live="polite">
        {icon ? (state === 'idle' ? '' : said) : said}
      </span>
    </button>
  )
}

/** A value to copy, for example a token or a command, with its copy button. */
export function CopyField({ value, label }: { value: string; label: string }) {
  return (
    <div className="copy-field">
      <code className="code-line" aria-label={label}>
        {value}
      </code>
      <CopyButton text={value} label={`Copy ${label.toLowerCase()}`} />
    </div>
  )
}
