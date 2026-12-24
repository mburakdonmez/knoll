import { ApiError } from '../api/client'
import type { NodeLink, Profile } from '../api/types'
import { useApp } from '../app-context'
import { usePoll } from '../hooks/usePoll'
import { relayHost } from '../lib/format'
import { linkDens } from '../lib/linkDens'
import { ConfirmDialog } from './ConfirmDialog'
import { DeletedDens } from './DeletedDens'

/** A link that goes with the profile, and the ids of its dens (null: not known). */
interface LinkRow {
  link: NodeLink
  dens: string[] | null
}

/**
 * Why the user must look again before the profile goes, or null. Someone can add a link or a den after the dialog
 * showed them. now is null when Knoll cannot read the links.
 */
function changed(shown: LinkRow[], now: LinkRow[] | null): string | null {
  const before = new Map(shown.map((r) => [r.link.id, r.dens]))
  if (!now || now.some((r) => before.get(r.link.id) && !r.dens))
    return 'Nothing is removed: Knoll cannot count the dens now. Read the text above, then confirm again.'
  const isNew = ({ link, dens }: LinkRow) => {
    const old = before.get(link.id)
    return old === undefined || (old !== null && dens?.some((id) => !old.includes(id)))
  }
  return now.some(isNew)
    ? 'Nothing is removed: a link or a den is new. Look at the new numbers, then confirm again. To delete all dens without this check, run `knoll profile rm <profile> --yes`.'
    : null
}

/** Signs out of a profile and removes it. It first shows the links that go too, and how many dens Knoll deletes with them. */
export function RemoveProfileDialog({ profile, onClose, onRemoved }: { profile: Profile; onClose: () => void; onRemoved: () => void }) {
  const { client } = useApp()
  // null: Knoll cannot read the links. That is not "no links".
  const read = async (signal?: AbortSignal): Promise<LinkRow[] | null> => {
    try {
      const links = (await client.links(signal)).filter((l) => l.profile === profile.name)
      const dens = await linkDens(client, links, signal)
      return links.map((link) => ({ link, dens: dens[link.id] }))
    } catch {
      return null
    }
  }
  const found = usePoll(read, 0, `profile-links:${profile.name}`)
  const rows = found.data
  const total = rows ? rows.reduce<number | null>((sum, r) => (sum === null || r.dens === null ? null : sum + r.dens.length), 0) : null

  return (
    <ConfirmDialog
      open
      title="Remove profile"
      confirmLabel={found.loading || total === 0 ? 'Remove profile' : 'Remove profile and delete its dens'}
      danger
      blocked={found.loading ? 'Knoll counts the dens of this profile' : undefined}
      onClose={onClose}
      onConfirm={async () => {
        if (rows) {
          const now = await read()
          const problem = changed(rows, now)
          if (problem) {
            found.mutate(() => now)
            throw new ApiError(0, 'conflict', problem)
          }
        }
        try {
          await client.removeProfile(profile.name, total === null ? null : rows!.flatMap((r) => r.dens ?? []))
        } catch (e) {
          if (e instanceof ApiError && e.status === 409) {
            const now = await read() // a link can have new dens
            found.mutate(() => now)
          }
          throw e
        }
        onRemoved()
      }}
    >
      <p>
        Sign out of <strong>{profile.user.email}</strong> on {relayHost(profile.relay_url)} and remove the profile?
      </p>
      {found.loading && <p className="muted">Knoll counts the dens of this profile…</p>}
      {!found.loading && !rows && (
        <>
          <p>This also removes the node links that this profile created, but Knoll cannot read them now.</p>
          <DeletedDens count={null} where="on this machine" teams={2} />
        </>
      )}
      {rows?.length === 0 && <p>This profile has no node links, so Knoll deletes no den.</p>}
      {rows && rows.length > 0 && (
        <>
          <p>This also removes {rows.length === 1 ? 'the node link' : `the ${rows.length} node links`} that this profile created:</p>
          <ul aria-label="Links of this profile">
            {rows.map(({ link, dens }) => (
              <li key={link.id}>
                <strong>{link.team_name || link.team_id}</strong> on {relayHost(link.relay_url)}:{' '}
                {dens === null ? 'number of dens not known' : dens.length === 1 ? '1 den' : `${dens.length} dens`}
              </li>
            ))}
          </ul>
          <DeletedDens count={total} where="on this machine" teams={rows.length} />
        </>
      )}
    </ConfirmDialog>
  )
}
