import { useContext } from 'react'
import { AppContext } from '../app-context'
import { explainError } from '../lib/errors'

export function ErrorNote({ error, onRetry }: { error: unknown; onRetry?: () => void }) {
  const plan = useContext(AppContext)?.me.team?.plan
  if (!error) return null
  const { title, detail } = explainError(error, plan)
  return (
    <div className="callout error" role="alert">
      <div>
        <strong>{title}.</strong> {detail}
      </div>
      {onRetry && (
        <button type="button" className="btn small" onClick={onRetry}>
          Try again
        </button>
      )}
    </div>
  )
}
