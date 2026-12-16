import { useId, type ReactNode } from 'react'

export function Section({ title, children, description }: { title: string; description?: string; children: ReactNode }) {
  const id = useId()
  return (
    <section className="card stack" aria-labelledby={id}>
      <div>
        <h2 id={id} className="h3">
          {title}
        </h2>
        {description && <p className="muted small">{description}</p>}
      </div>
      {children}
    </section>
  )
}
