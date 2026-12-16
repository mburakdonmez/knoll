import { useState } from 'react'
import {
  deleteLocalRecording,
  deleteRecording,
  downloadToLocal,
  listLocalRecordings,
  listRecordings,
  recordingFileResponse,
  revealLocalRecording,
  stopLocalRecording,
  stopRecording,
} from '../../api/recording'
import type { Den, NodeSummary, Recording } from '../../api/types'
import { useApp } from '../../app-context'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { ErrorNote } from '../../components/ErrorNote'
import { Menu } from '../../components/Menu'
import { NeedsUpgrade } from '../../components/fleet/Upgrade'
import { eta } from '../../components/engine/format'
import { RecMark } from '../../components/recording/RecMark'
import { useLocalDestination } from '../../components/recording/useLocalDestination'
import { usePoll } from '../../hooks/usePoll'
import { notAllowed } from '../../lib/allowed'
import { BROWSER_ID_PREFIX, forgetBrowserRecording, stopBrowserRecording, useBrowserRecordings } from '../../lib/browserRecordings'
import { hasFeature } from '../../lib/features'
import { dateTime, relativeTime } from '../../lib/format'
import { useJobs } from '../../lib/jobs'
import { elapsedSec, fileName, ofDen, STOP_REASON_LABEL, useNow } from '../../lib/recording'
import { saveDownload } from './files/download'
import { fileSize } from './files/format'

interface Props {
  nodeId: string
  den: Den
  /** The node of the den; undefined while the node list loads. */
  node: NodeSummary | undefined
  active: boolean
  mayUse: boolean
}

/** A node older than the recording API gets the upgrade chip, never the recording calls. */
export function RecordingsTab(props: Props) {
  const { node, mayUse } = props
  if (!node) return <p className="muted">Loading recordings…</p>
  if (!hasFeature(node, 'record')) {
    return (
      <div className="callout" role="note">
        <p>Recording needs a newer Knoll on {node.name}.</p>
        <NeedsUpgrade node={node} feature="record" />
      </div>
    )
  }
  if (!mayUse) {
    return (
      <div className="empty card">
        <p className="muted">{notAllowed('use', 'den')}</p>
      </div>
    )
  }
  return <RecordingsPanel {...props} />
}

interface Lists {
  node: Recording[]
  local: Recording[]
  localError?: unknown
}

const isBrowser = (r: Recording) => r.id.startsWith(BROWSER_ID_PREFIX)

function RecordingsPanel({ nodeId, den, node, active }: Props) {
  const { client } = useApp()
  const jobs = useJobs()
  const dest = useLocalDestination()
  const browser = useBrowserRecordings()
  const [fast, setFast] = useState(false)
  const lists = usePoll<Lists>(
    async (signal) => {
      const [nodeList, local] = await Promise.all([
        listRecordings(client, nodeId, den.id, signal),
        dest.mode === 'browser'
          ? Promise.resolve({ list: [] as Recording[] })
          : listLocalRecordings(client, signal).then(
              (list) => ({ list, error: undefined as unknown }),
              (error: unknown) => ({ list: [] as Recording[], error }),
            ),
      ])
      const mine = ofDen(local.list, nodeId, den.id)
      setFast([...nodeList, ...mine].some((r) => r.state === 'running'))
      return { node: nodeList, local: mine, localError: 'error' in local ? local.error : undefined }
    },
    active ? (fast ? 2000 : 10_000) : 0,
    `recordings:${nodeId}:${den.id}:${active}`,
  )
  const [busy, setBusy] = useState<ReadonlySet<string>>(() => new Set())
  const [error, setError] = useState<unknown>(null)
  const [notice, setNotice] = useState<string | null>(null)
  const [deleting, setDeleting] = useState<Recording | null>(null)

  const rows = [...(lists.data?.node ?? []), ...(lists.data?.local ?? []), ...ofDen(browser, nodeId, den.id)].sort(
    (a, b) => Date.parse(b.started_at) - Date.parse(a.started_at),
  )
  const anyRunning = rows.some((r) => r.state === 'running')
  const now = useNow(anyRunning)

  const run = async (id: string, fn: () => Promise<string | null | void>) => {
    setBusy((s) => new Set(s).add(id))
    setError(null)
    setNotice(null)
    try {
      setNotice((await fn()) ?? null)
    } catch (err) {
      setError(err)
    } finally {
      setBusy((s) => {
        const next = new Set(s)
        next.delete(id)
        return next
      })
    }
  }

  const stop = (r: Recording) =>
    run(r.id, async () => {
      if (isBrowser(r)) return stopBrowserRecording(r.id)
      if (r.where === 'node') {
        await stopRecording(client, nodeId, den.id, r.id)
        jobs?.reload()
      } else {
        await stopLocalRecording(client, r.id)
        jobs?.reloadLocal()
      }
      lists.reload()
    })

  const download = (r: Recording, part: number) =>
    run(r.id, async () => {
      const name = fileName(r.parts?.[part - 1]?.path ?? r.path)
      if (dest.mode === 'browser') {
        await saveDownload(name, () => recordingFileResponse(client, nodeId, den.id, r.id, part))
        return null
      }
      const path = await dest.choose('Download recording', name)
      if (path === null) return null
      const saved = await downloadToLocal(client, { node: nodeId, den: den.id, recording: r.id, part, path })
      return `Saved: ${saved.path}`
    })

  const reveal = (r: Recording) => run(r.id, () => revealLocalRecording(client, r.id))

  const remove = async (r: Recording) => {
    if (r.where === 'node') await deleteRecording(client, nodeId, den.id, r.id)
    else await deleteLocalRecording(client, r.id)
    lists.mutate((prev) => prev && { ...prev, node: prev.node.filter((x) => x.id !== r.id), local: prev.local.filter((x) => x.id !== r.id) })
    lists.reload()
    if (r.where === 'local') jobs?.reloadLocal()
  }

  return (
    <div className="stack recordings-tab">
      <ErrorNote error={error ?? lists.error ?? lists.data?.localError} />
      {notice && (
        <div className="callout ok" role="status">
          {notice}
        </div>
      )}
      <div className="card flush">
        {lists.loading ? (
          <p className="rec-empty muted">Loading recordings…</p>
        ) : rows.length === 0 ? (
          <p className="rec-empty muted">No recordings yet. Select Record to start one.</p>
        ) : (
          <div className="table-wrap">
            <table className="table recordings-table" aria-label="Recordings">
              <thead>
                <tr>
                  <th>State</th>
                  <th>Where</th>
                  <th>Size</th>
                  <th>Length</th>
                  <th>Started</th>
                  <th>
                    <span className="sr-only">Actions</span>
                  </th>
                </tr>
              </thead>
              <tbody>
                {rows.map((r) => {
                  const parts = r.parts?.length ?? 0
                  const running = r.state === 'running'
                  const working = busy.has(r.id)
                  const file = fileName(r.path)
                  return (
                    <tr key={r.id} data-recording={r.id}>
                      <td>
                        {running ? (
                          <RecMark label="Recording" />
                        ) : r.state === 'failed' ? (
                          <span className="badge state-error" title={r.error}>
                            <span className="badge-dot" aria-hidden="true" />
                            Failed
                          </span>
                        ) : (
                          <span className="badge state-running">
                            <span className="badge-dot" aria-hidden="true" />
                            {r.stop_reason ? STOP_REASON_LABEL[r.stop_reason] : 'Done'}
                          </span>
                        )}
                        {r.state === 'failed' && r.error && <p className="small danger-text rec-error">{r.error}</p>}
                      </td>
                      <td className="rec-where">
                        {r.where === 'local' ? (
                          <span className="chip local-chip">{isBrowser(r) ? 'Browser' : 'Local'}</span>
                        ) : (
                          <span className="small">{node?.name ?? nodeId}</span>
                        )}{' '}
                        <span className="mono small rec-path" title={r.path}>
                          {r.path}
                        </span>
                        {parts > 1 && <span className="chip">{parts} parts</span>}
                      </td>
                      <td className="nowrap">{fileSize(r.bytes)}</td>
                      <td className="nowrap mono">{eta(elapsedSec(r, now))}</td>
                      <td className="nowrap" title={dateTime(r.started_at)}>
                        {relativeTime(r.started_at)}
                      </td>
                      <td>
                        <span className="actions nowrap">
                          {running && (
                            <button type="button" className="btn small" aria-label={`Stop ${file}`} disabled={working} onClick={() => void stop(r)}>
                              Stop
                            </button>
                          )}
                          {!running && r.where === 'node' && parts > 1 && (
                            <Menu label="Download" ariaLabel={`Download ${file}`}>
                              {(close) => (
                                <ul className="menu-list">
                                  {r.parts!.map((p, i) => (
                                    <li key={p.path}>
                                      <button
                                        type="button"
                                        className="menu-item"
                                        onClick={() => {
                                          close()
                                          void download(r, i + 1)
                                        }}
                                      >
                                        <span>Part {i + 1}</span>
                                        <span className="muted small">{fileSize(p.bytes)}</span>
                                      </button>
                                    </li>
                                  ))}
                                </ul>
                              )}
                            </Menu>
                          )}
                          {!running && r.where === 'node' && parts <= 1 && (
                            <button type="button" className="btn small" aria-label={`Download ${file}`} disabled={working} onClick={() => void download(r, 1)}>
                              Download
                            </button>
                          )}
                          {r.where === 'local' && !isBrowser(r) && (
                            <button type="button" className="btn small" aria-label={`Open folder of ${file}`} disabled={working} onClick={() => void reveal(r)}>
                              Open folder
                            </button>
                          )}
                          {!running &&
                            (isBrowser(r) ? (
                              <button type="button" className="btn ghost small" aria-label={`Remove ${file} from the list`} onClick={() => forgetBrowserRecording(r.id)}>
                                Remove
                              </button>
                            ) : (
                              <button type="button" className="btn ghost small danger-text" aria-label={`Delete ${file}`} disabled={working} onClick={() => setDeleting(r)}>
                                Delete
                              </button>
                            ))}
                        </span>
                      </td>
                    </tr>
                  )
                })}
              </tbody>
            </table>
          </div>
        )}
      </div>
      {dest.dialog}
      <ConfirmDialog
        open={deleting !== null}
        title="Delete recording"
        confirmLabel="Delete recording"
        danger
        onClose={() => setDeleting(null)}
        onConfirm={() => remove(deleting!)}
      >
        <p>
          Delete <strong>{deleting ? fileName(deleting.path) : ''}</strong>? Its files are removed from{' '}
          {deleting?.where === 'local' ? 'this machine' : `${node?.name ?? 'the node'}`}. You cannot undo this.
        </p>
      </ConfirmDialog>
    </div>
  )
}
