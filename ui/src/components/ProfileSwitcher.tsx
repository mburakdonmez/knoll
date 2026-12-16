import { useState } from 'react'
import { useLocation } from 'wouter'
import type { Profile } from '../api/types'
import { useApp } from '../app-context'
import { usePoll } from '../hooks/usePoll'
import { relayHost } from '../lib/format'
import { Ellipsis } from './Ellipsis'
import { Menu } from './Menu'

export function ProfileStatus({ p }: { p: Profile }) {
  return (
    <span className={`badge ${p.valid ? 'state-running' : 'state-error'}`} title={p.valid ? undefined : 'Sign in again'}>
      <span className="badge-dot" aria-hidden="true" />
      {p.valid ? 'Signed in' : 'Session expired'}
    </span>
  )
}

/** Local context: the relay accounts of this client. The current one is the CLI default. */
export function ProfileSwitcher() {
  const { client } = useApp()
  const [, navigate] = useLocation()
  const profiles = usePoll((signal) => client.profiles(signal), 15_000, 'profiles')
  const [busy, setBusy] = useState(false)
  const list = profiles.data ?? []
  const current = list.find((p) => p.current)

  return (
    <Menu
      className="profile-switcher"
      ariaLabel={`Profile: ${current ? current.user.email : 'none'}. Switch profile`}
      label={
        <span className="menu-label">
          {current ? (
            <>
              <span className={`status-dot ${current.valid ? 'connected' : 'closed'}`} aria-hidden="true" />
              <strong><Ellipsis text={current.user.email} /></strong> <span className="muted small">{relayHost(current.relay_url)}</span>
            </>
          ) : (
            <span className="muted">No profile</span>
          )}
        </span>
      }
    >
      {(close) => (
        <>
          {list.length === 0 && <p className="muted small menu-note">No relay accounts on this machine yet.</p>}
          <ul className="menu-list" aria-label="Profiles">
            {list.map((p) => (
              <li key={p.name}>
                <button
                  type="button"
                  className={p.current ? 'menu-item active' : 'menu-item'}
                  aria-current={p.current ? 'true' : undefined}
                  disabled={busy}
                  onClick={() => {
                    close()
                    if (p.current) return
                    setBusy(true)
                    void client
                      .useProfile(p.name)
                      .then(() => profiles.reload())
                      .catch(() => profiles.reload())
                      .finally(() => setBusy(false))
                  }}
                >
                  <span className="menu-item-main">
                    <strong><Ellipsis text={p.user.email} /></strong>
                    <span className="muted small">{relayHost(p.relay_url)}</span>
                  </span>
                  <ProfileStatus p={p} />
                </button>
              </li>
            ))}
          </ul>
          <div className="menu-foot">
            <button
              type="button"
              className="btn small ghost"
              onClick={() => {
                close()
                navigate('/profiles')
              }}
            >
              Manage profiles
            </button>
            <button
              type="button"
              className="btn small"
              onClick={() => {
                close()
                navigate('/profiles?add=1')
              }}
            >
              Add profile
            </button>
          </div>
        </>
      )}
    </Menu>
  )
}
