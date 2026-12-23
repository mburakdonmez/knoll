import type { Profile } from '../api/types'
import { useApp } from '../app-context'
import { usePoll } from '../hooks/usePoll'
import { relayHost } from '../lib/format'
import { linkDens } from '../lib/linkDens'
import { ConfirmDialog } from './ConfirmDialog'
import { DeletedDens } from './DeletedDens'

/** Signs out of a profile and removes it. It first shows the links that go too, and how many dens Knoll deletes with them. */
export function RemoveProfileDialog({ profile, onClose, onRemoved }: { profile: Profile; onClose: () => void; onRemoved: () => void }) {
  const { client } = useApp()
  const found = usePoll(
    async (signal) => {
      const links = (await client.links(signal)).filter((l) => l.profile === profile.name)
      const dens = await linkDens(client, links, signal)
      return links.map((link) => ({ link, dens: dens[link.id] }))
    },
    0,
    `profile-links:${profile.name}`,
  )
  // A failed read of the links is not "no links".
  const rows = found.error ? undefined : found.data
  const total = rows ? rows.reduce<number | null>((sum, r) => (sum === null || r.dens === null ? null : sum + r.dens), 0) : null

  return (
    <ConfirmDialog
      open
      title="Remove profile"
      confirmLabel={found.loading || total === 0 ? 'Remove profile' : 'Remove profile and delete its dens'}
      danger
      blocked={found.loading ? 'Knoll counts the dens of this profile' : undefined}
      onClose={onClose}
      onConfirm={async () => {
        await client.removeProfile(profile.name)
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
                {dens === null ? 'number of dens not known' : dens === 1 ? '1 den' : `${dens} dens`}
              </li>
            ))}
          </ul>
          <DeletedDens count={total} where="on this machine" teams={rows.length} />
        </>
      )}
    </ConfirmDialog>
  )
}
