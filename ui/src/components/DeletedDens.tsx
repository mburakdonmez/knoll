interface DeletedDensProps {
  count: number | null | undefined
  where: string
  polled?: boolean
  teams?: number
}

/**
 * Which dens a remove of links deletes. count: undefined while it loads, null when it is not known.
 * polled: the count is from the last check of the relay, so 0 does not prove that there is no den.
 * teams: the number of links that go, one for each team.
 */
export function DeletedDens({ count, where, polled = false, teams = 1 }: DeletedDensProps) {
  const who = teams === 1 ? 'this team' : 'these teams'
  if (count === 0 && polled)
    return (
      <p className="danger-text">
        No dens at the last check. <strong>Knoll deletes each den that this team has {where}</strong>, with all files in it. You cannot undo
        this.
      </p>
    )
  if (count === 0)
    return (
      <p>
        {teams === 1 ? 'This team has' : 'These teams have'} no dens {where}, so Knoll deletes no den.
      </p>
    )
  const what = count == null ? 'all dens' : count === 1 ? '1 den' : `${count} dens`
  return (
    <p className="danger-text">
      <strong>
        This deletes {what} that {who} created {where}
      </strong>
      , with all files in {count === 1 ? 'it' : 'them'}. You cannot undo this.
      {count === undefined && ' Knoll counts the dens…'}
      {count === null && ' The number of dens is not known.'}
    </p>
  )
}
