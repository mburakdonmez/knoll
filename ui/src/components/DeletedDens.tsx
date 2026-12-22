/** Which dens a remove of a link deletes. count: undefined while it loads, null when it is not known. */
export function DeletedDens({ count, where }: { count: number | null | undefined; where: string }) {
  if (count === 0) return <p>This team has no dens {where}, so Knoll deletes no den.</p>
  const what = count == null ? 'all dens' : count === 1 ? '1 den' : `${count} dens`
  return (
    <p className="danger-text">
      <strong>
        This deletes {what} that this team created {where}
      </strong>
      , with all files in {count === 1 ? 'it' : 'them'}. You cannot undo this.
      {count === undefined && ' Knoll counts the dens…'}
      {count === null && ' The number of dens is not known.'}
    </p>
  )
}
