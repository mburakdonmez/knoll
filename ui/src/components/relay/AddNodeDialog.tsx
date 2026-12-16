import { useEffect, useMemo, useState } from 'react'
import { Link } from 'wouter'
import type { InstallInfo, Pairing } from '../../api/types'
import { useApp } from '../../app-context'
import { usePoll } from '../../hooks/usePoll'
import { relayHasFeature } from '../../lib/features'
import { nodeHref } from '../../lib/nodes'
import type { NodeTeam, RelayView } from '../../lib/relays'
import { CopyButton } from '../CopyButton'
import { Dialog } from '../Dialog'
import { ErrorNote } from '../ErrorNote'

type Platform = 'linux' | 'macos' | 'windows'
type Kind = 'cli' | 'app' | 'brew'
const PLATFORMS: { id: Platform; label: string; kinds: { id: Kind; label: string }[] }[] = [
  { id: 'linux', label: 'Linux', kinds: [{ id: 'cli', label: 'Server/CLI' }] },
  {
    id: 'macos',
    label: 'macOS',
    kinds: [
      { id: 'app', label: 'Desktop app' },
      { id: 'cli', label: 'Server/CLI' },
      { id: 'brew', label: 'Homebrew' },
    ],
  },
  {
    id: 'windows',
    label: 'Windows',
    kinds: [
      { id: 'app', label: 'Desktop app' },
      { id: 'cli', label: 'Server/CLI' },
    ],
  },
]

/** "m:ss" until the time, or null when it is past. */
function timeLeft(until: string, now: number): string | null {
  const s = Math.floor((new Date(until).getTime() - now) / 1000)
  if (s <= 0) return null
  return `${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}`
}

/** Add a node: team, platform, then the install commands with a one-time pairing code. Waits for the node. */
export function AddNodeDialog({ view, teams, onClose, onConnected }: { view: RelayView; teams: NodeTeam[]; onClose: () => void; onConnected: () => void }) {
  const [step, setStep] = useState<1 | 2 | 3>(1)
  const [teamId, setTeamId] = useState(teams.length === 1 ? teams[0].id : '')
  const [platform, setPlatform] = useState<Platform>('linux')
  const [kind, setKind] = useState<Kind>('cli')
  const team = teams.find((t) => t.id === teamId)
  const install = relayHasFeature(view.info, 'install')
  const [pairing, setPairing] = useState<Pairing | null>(null)
  const [before, setBefore] = useState<Set<string> | null>(null)
  const [error, setError] = useState<unknown>(null)
  const [busy, setBusy] = useState(false)
  const newCode = async (t: NodeTeam) => {
    setBusy(true)
    setError(null)
    try {
      const known = new Set((await t.nodes()).map((n) => n.id))
      setPairing(await t.pair())
      setBefore(known)
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }
  const info = usePoll(() => (install ? view.api.installInfo() : Promise.resolve(null)), 0, `relay-install:${view.url}:${view.api.prefix}:${install}`)

  return (
    <Dialog open title="Add a node" onClose={onClose} wide>
      <div className="stack">
        <ol className="wizard-steps" aria-label="Steps">
          {(['Team', 'Platform', 'Commands'] as const).map((label, i) => (
            <li key={label} aria-current={step === i + 1 ? 'step' : undefined} className={step === i + 1 ? 'active' : step > i + 1 ? 'done' : ''}>
              {i + 1}. {label}
            </li>
          ))}
        </ol>
        {step === 1 && (
          <>
            <label className="field">
              <span className="label">Team</span>
              <select value={teamId} onChange={(e) => setTeamId(e.target.value)} autoFocus>
                <option value="">Choose a team</option>
                {teams.map((t) => (
                  <option key={t.id} value={t.id}>
                    {t.name}
                  </option>
                ))}
              </select>
              <span className="help">The node joins this team. You see the teams where you may add nodes.</span>
            </label>
            <div className="actions">
              <button type="button" className="btn" onClick={onClose}>
                Cancel
              </button>
              <button type="button" className="btn primary" disabled={!team} onClick={() => setStep(2)}>
                Next
              </button>
            </div>
          </>
        )}
        {step === 2 && (
          <>
            <PlatformPicker platform={platform} kind={kind} onChange={(p, k) => {
              setPlatform(p)
              setKind(k)
            }} />
            <p className="muted small">{platformHelp(platform, kind)}</p>
            <div className="actions">
              <button type="button" className="btn" onClick={() => setStep(1)}>
                Back
              </button>
              <button
                type="button"
                className="btn primary"
                onClick={() => {
                  if (pairing?.team_id !== team?.id) void newCode(team!)
                  setStep(3)
                }}
              >
                Show the commands
              </button>
            </div>
          </>
        )}
        {step === 3 && team && (
          <CommandsStep
            relayUrl={view.url}
            team={team}
            pairing={pairing?.team_id === team.id ? pairing : null}
            before={pairing?.team_id === team.id ? before : null}
            busy={busy}
            error={error}
            onNewCode={() => void newCode(team)}
            platform={platform}
            kind={kind}
            onPlatform={(p, k) => {
              setPlatform(p)
              setKind(k)
            }}
            info={install ? info.data : null}
            infoError={info.error}
            onBack={() => setStep(2)}
            onClose={onClose}
            onConnected={onConnected}
          />
        )}
      </div>
    </Dialog>
  )
}

function PlatformPicker({ platform, kind, onChange }: { platform: Platform; kind: Kind; onChange: (p: Platform, k: Kind) => void }) {
  const kinds = PLATFORMS.find((p) => p.id === platform)!.kinds
  return (
    <div className="stack tight">
      <div className="segmented" role="tablist" aria-label="Platform">
        {PLATFORMS.map((p) => (
          <button
            key={p.id}
            type="button"
            role="tab"
            aria-selected={platform === p.id}
            className={platform === p.id ? 'active' : ''}
            onClick={() => onChange(p.id, p.kinds.some((k) => k.id === kind) ? kind : p.kinds[0].id)}
          >
            {p.label}
          </button>
        ))}
      </div>
      {kinds.length > 1 && (
        <div className="segmented compact" role="tablist" aria-label="Install type">
          {kinds.map((k) => (
            <button key={k.id} type="button" role="tab" aria-selected={kind === k.id} className={kind === k.id ? 'active' : ''} onClick={() => onChange(platform, k.id)}>
              {k.label}
            </button>
          ))}
        </div>
      )}
    </div>
  )
}

function platformHelp(p: Platform, k: Kind): string {
  if (k === 'app') return 'The desktop app runs Knoll while you are signed in, with a window and a menu bar or tray icon.'
  if (k === 'brew') return 'Homebrew installs the knoll command. Knoll then runs in the background at login.'
  if (p === 'linux') return 'For a server or a desktop: the knoll command runs in the background at boot.'
  return 'The knoll command runs in the background at login, without a window.'
}

interface Command {
  label: string
  text: string
}

/** The commands, the "what this does" list and the download link of one platform. */
function commandsFor(p: Platform, k: Kind, relay: string, code: string, info: InstallInfo | null | undefined) {
  const served = !!info?.ready
  const v = info?.version
  const sh = info?.script_url ?? `${relay}/install.sh`
  const base = served ? ` --base ${info!.release_base}` : ''
  const link = `knoll link add --relay ${relay} --code ${code}`
  const commands: Command[] = []
  const does: string[] = []
  let download: { url: string; label: string } | null = null
  if (info === null && k !== 'app') {
    commands.push({ label: 'After you install Knoll, run on the new machine', text: link })
    does.push(
      'This relay runs a Knoll older than v0.2.5: it does not serve the installer. Install Knoll from its release page first.',
      'The command links the machine to the team with the one-time code.',
      'Then run knoll serve on the machine, or set it up as a service.',
    )
  } else if (k === 'cli' && p !== 'windows') {
    commands.push({ label: 'Run in a terminal on the new machine', text: `curl -fsSL ${sh} | sh -s --${base} --relay ${relay} --pair ${code} --service` })
    does.push(
      served ? `Downloads Knoll v${v} from this relay and checks it with the signed checksums.` : 'Downloads Knoll from GitHub and checks the checksum.',
      'Installs knoll to ~/.local/bin. No sudo.',
      'Links the machine to the team with the one-time code.',
      p === 'linux' ? 'Runs knoll serve at boot: a systemd user service with lingering (a system service as root).' : 'Runs knoll serve at login: a launchd agent.',
    )
  } else if (k === 'cli') {
    const ps = info?.ps_script_url ?? `${relay}/install.ps1`
    const psBase = served ? ` -Base ${info!.release_base}` : ''
    commands.push({ label: 'Run in PowerShell on the new machine', text: `& ([scriptblock]::Create((irm ${ps})))${psBase} -Relay ${relay} -Pair ${code} -Service` })
    does.push(
      served ? `Downloads Knoll v${v} from this relay and checks it with the signed checksums.` : 'Downloads Knoll from GitHub and checks the checksum.',
      'Installs knoll.exe to %LOCALAPPDATA%\\Knoll\\bin and adds it to your PATH. No administrator rights.',
      'Links the machine to the team with the one-time code.',
      'Runs knoll serve at logon, without a window: a scheduled task.',
    )
  } else if (k === 'brew') {
    commands.push(
      { label: '1. Install with Homebrew', text: 'brew install --formula mburakdonmez/knoll/knoll' },
      { label: '2. Link and run at login', text: `curl -fsSL ${sh} | sh -s -- --skip-install --relay ${relay} --pair ${code} --service` },
    )
    does.push(
      'Homebrew installs and updates knoll.',
      'The second command downloads nothing. It links the machine to the team with the one-time code.',
      'Runs knoll serve at login: a launchd agent.',
    )
  } else {
    const name = p === 'macos' ? `Knoll-${v}-macos-universal.dmg` : `Knoll-${v}-windows-amd64-setup.exe`
    if (served && v && info.files?.includes(name)) download = { url: `${info.release_base}/download/v${v}/${name}`, label: `Download ${name}` }
    commands.push({ label: 'Or link from a terminal after the install', text: link })
    does.push(
      p === 'macos' ? 'Open the disk image and move Knoll to Applications.' : 'Run the setup. No administrator rights.',
      'Open Knoll, then Settings → This machine → Share this machine with a team → Pairing code.',
      'Enter the relay URL and the code. The app starts at login.',
    )
  }
  return { commands, does, download }
}

function CommandsStep({
  relayUrl,
  team,
  pairing,
  before,
  busy,
  error,
  onNewCode,
  platform,
  kind,
  onPlatform,
  info,
  infoError,
  onBack,
  onClose,
  onConnected,
}: {
  relayUrl: string
  team: NodeTeam
  pairing: Pairing | null
  /** The node ids of the team before the code. */
  before: Set<string> | null
  busy: boolean
  error: unknown
  onNewCode: () => void
  platform: Platform
  kind: Kind
  onPlatform: (p: Platform, k: Kind) => void
  info: InstallInfo | null | undefined
  infoError: unknown
  onBack: () => void
  onClose: () => void
  onConnected: () => void
}) {
  const { client } = useApp()
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    const t = window.setInterval(() => setNow(Date.now()), 1000)
    return () => window.clearInterval(t)
  }, [])

  const nodes = usePoll(() => (before ? team.nodes() : Promise.resolve([])), before ? 3000 : 0, `add-node:${team.id}:${before ? 'on' : 'off'}`)
  const added = (nodes.data ?? []).find((n) => before && !before.has(n.id))
  const connected = added?.online ? added : undefined
  const hub = usePoll((signal) => (connected ? client.nodes(signal) : Promise.resolve([])), connected ? 3000 : 0, `add-node-hub:${connected?.id ?? ''}`)
  const reachable = connected && (hub.data ?? []).find((h) => h.via !== 'local' && h.id === connected.id && (h.team_id ?? team.id) === team.id)
  useEffect(() => {
    if (connected) onConnected()
    // Reload the list once per new node.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [connected?.id])

  const left = pairing ? timeLeft(pairing.expires_at, now) : null
  const code = pairing?.code ?? 'XXXX-XXXX'
  const { commands, does, download } = useMemo(() => commandsFor(platform, kind, relayUrl, code, info), [platform, kind, relayUrl, code, info])

  return (
    <>
      <PlatformPicker platform={platform} kind={kind} onChange={onPlatform} />
      {info && !info.ready && (
        <div className="callout warn" role="note">
          The relay cannot serve Knoll{info.version ? ` v${info.version}` : ''}: {info.error}. The commands below download from GitHub.
          GitHub limits requests without a token: if a download fails, set KNOLL_RELEASE_TOKEN to a GitHub token.
        </div>
      )}
      <ErrorNote error={infoError} />
      <div className="pairing-row" aria-live="polite">
        <span className="label">Pairing code</span>
        <code className="pairing-code">{pairing ? pairing.code : '…'}</code>
        <span className="muted small">
          {pairing &&
            (added ? `For ${team.name}. Used by ${added.name}.` : left ? `For ${team.name}. One use. ${left} left.` : 'The code expired. Make a new code.')}
        </span>
        <button type="button" className="btn small" disabled={busy} onClick={onNewCode}>
          {busy ? 'Making…' : 'New code'}
        </button>
      </div>
      <ErrorNote error={error} />
      {download && (
        <a className="btn primary" href={download.url} download>
          {download.label}
        </a>
      )}
      {commands.map((c) => (
        <div key={c.label} className="field">
          <span className="label">{c.label}</span>
          <div className="copy-field wrap">
            <code className="code-line" aria-label={c.label}>
              {c.text}
            </code>
            <CopyButton text={c.text} />
          </div>
        </div>
      ))}
      <div>
        <span className="label">What this does</span>
        <ol className="steps small">
          {does.map((d) => (
            <li key={d}>{d}</li>
          ))}
        </ol>
      </div>
      <div className="node-wait" role="status">
        {connected ? (
          <span className="ok-text">
            Connected: {reachable ? <Link href={nodeHref(reachable)}>{connected.name}</Link> : <strong>{connected.name}</strong>}
          </span>
        ) : added ? (
          <span>Registered: {added.name}. Waiting for it to connect…</span>
        ) : (
          <span className="muted">Waiting for the new node…</span>
        )}
      </div>
      <div className="actions">
        <button type="button" className="btn" onClick={onBack}>
          Back
        </button>
        <button type="button" className={connected ? 'btn primary' : 'btn'} onClick={onClose}>
          {connected ? 'Done' : 'Close'}
        </button>
      </div>
    </>
  )
}
