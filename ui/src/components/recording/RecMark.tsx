/** Red dot and "REC": a recording runs. */
export function RecMark({ label = 'REC' }: { label?: string }) {
  return (
    <span className="rec-mark" title="Recording">
      <span className="rec-dot" aria-hidden="true" />
      {label}
    </span>
  )
}
