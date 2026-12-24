import type { Engine } from '../../api/types'

interface Props {
  engine: Engine
  /** The node is not this machine: only its operator gets the endpoint. */
  remote?: boolean
  disabled: boolean
  disabledReason?: string
  /** Connects to a custom Docker endpoint. */
  onConnect: (endpoint: string) => void
}

/** The dens whose container is in another engine than the one in use, and what to do. */
export function OtherEngines({ engine: e, remote, disabled, disabledReason, onConnect }: Props) {
  const others = e.other_engines ?? []
  if (others.length === 0) return null
  return (
    <div className="callout warn stack engine-others small" role="note" data-testid="engine-others">
      {others.map((o, i) => (
        <div key={i} className="stack">
          <p>
            <strong>
              {o.dens === 1 ? '1 den is' : `${o.dens} dens are`} in another engine.
            </strong>{' '}
            {o.endpoint
              ? 'Its last endpoint was:'
              : remote
                ? 'Ask the operator of the node to select that engine.'
                : 'Knoll does not know its endpoint.'}
          </p>
          {o.endpoint && <code className="engine-endpoint-value">{o.endpoint}</code>}
          {o.endpoint && o.endpoint !== e.endpoint && (
            <div>
              <button
                type="button"
                className="btn small"
                disabled={disabled}
                title={disabledReason}
                onClick={() => onConnect(o.endpoint!)}
              >
                Use this endpoint
              </button>
            </div>
          )}
        </div>
      ))}
      <p>
        If that engine was reset or removed, delete these dens on the Dens page: Knoll then offers to remove them from Knoll
        only. For many dens, use <code>knoll den rm --forget</code>.
      </p>
    </div>
  )
}
