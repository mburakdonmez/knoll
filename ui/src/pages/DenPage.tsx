import { useRef, useState, type KeyboardEvent } from 'react'
import { Link, useLocation, useSearch } from 'wouter'
import type { Den, NodeSummary, SecretUseAction } from '../api/types'
import { useApp } from '../app-context'
import { ConfirmDialog } from '../components/ConfirmDialog'
import { DeleteDenDialog } from '../components/DeleteDenDialog'
import { ErrorNote } from '../components/ErrorNote'
import { KeyIcon, KindIcon } from '../components/Icons'
import { StateBadge } from '../components/StateBadge'
import { TemporaryBadge } from '../components/TemporaryBadge'
import { MiniProgress } from '../components/engine/MiniProgress'
import { NeedsUpgrade } from '../components/fleet/Upgrade'
import { RecIndicator } from '../components/recording/RecIndicator'
import { RecordDialog } from '../components/recording/RecordDialog'
import { RecMark } from '../components/recording/RecMark'
import { ScreenshotMenu } from '../components/recording/ScreenshotMenu'
import { useDenRecordings } from '../hooks/useDenRecordings'
import { usePoll } from '../hooks/usePoll'
import { useNodeRelay } from '../hooks/useNodeRelay'
import { useTabFocus } from '../hooks/useTabFocus'
import { can, notAllowed, viewOnly } from '../lib/allowed'
import { TagEditor } from '../components/TagEditor'
import { denHref, denStateLabel, keepBlocked, startable } from '../lib/dens'
import { hasFeature } from '../lib/features'
import { openJobsPanel, useJobs } from '../lib/jobs'
import { openedByHistory } from '../lib/navigation'
import { denResources, isolationName, relativeTime } from '../lib/format'
import { engineName } from '../lib/images'
import { tabForKey } from '../lib/tabKeys'
import { ActivityTab } from './den/ActivityTab'
import { DenSecrets } from './den/DenSecrets'
import { CloneDenDialog } from './den/CloneDenDialog'
import { CloneStatus } from './den/CloneStatus'
import { ExportDenDialog } from './den/ExportDenDialog'
import { ExecPanel } from './den/ExecPanel'
import { FilesPanel } from './den/FilesPanel'
import { LogsPanel } from './den/LogsPanel'
import { MicrophoneProvider } from './den/MicrophoneProvider'
import { PortsTab } from './den/PortsTab'
import { PublicBadge } from './den/ports/PublicBadge'
import { RecordingsTab } from './den/RecordingsTab'
import { SecretUseDialog } from './den/SecretUseDialog'
import { TerminalView } from './den/TerminalView'
import { VncViewer } from './den/VncViewer'
import { UsageTab } from './den/UsageTab'

type Tab = 'display' | 'terminal' | 'files' | 'logs' | 'activity' | 'exec' | 'ports' | 'recordings' | 'usage'

const TAB_LABELS: Record<Tab, string> = {
  display: 'Display',
  terminal: 'Terminal',
  files: 'Files',
  logs: 'Logs',
  activity: 'Activity',
  exec: 'Run command',
  ports: 'Ports',
  recordings: 'Recordings',
  usage: 'Usage',
}

export default function DenPage({ nodeRef, denId, tab: rawTab }: { nodeRef: string; denId: string; tab?: string }) {
  const { client, reloadMe } = useApp()
  const nodeId = nodeRef
  const [, navigate] = useLocation()
  const [fast, setFast] = useState(true)
  const den = usePoll(
    async (signal) => {
      const b = await client.den(nodeId, denId, signal)
      setFast(b.state === 'creating')
      return b
    },
    fast ? 1500 : 5000,
    `den:${nodeId}:${denId}`,
  )
  const b = den.data
  const nodes = usePoll((signal) => client.nodes(signal), 0, 'nodes')
  const tabs: Tab[] =
    b?.kind === 'desktop'
      ? ['display', 'terminal', 'files', 'logs', 'activity', 'exec', 'ports', 'recordings', 'usage']
      : ['terminal', 'files', 'logs', 'activity', 'exec', 'ports', 'usage']
  // The address selects the tab. No tab, or one that this den does not have: the first one.
  const tab: Tab = tabs.includes(rawTab as Tab) ? (rawTab as Tab) : tabs[0]
  const [visited, setVisited] = useState<Set<Tab>>(() => new Set())
  if (b && !visited.has(tab)) setVisited(new Set(visited).add(tab))

  const [busy, setBusy] = useState(false)
  // A start or a restart runs, for up to some minutes. Stop and Delete stay possible: the node then ends it.
  const [starting, setStarting] = useState(false)
  const userEnded = useRef(false)
  const [actionError, setActionError] = useState<unknown>(null)
  const [deleting, setDeleting] = useState(false)
  const [stoppingRec, setStoppingRec] = useState(false)
  const [recordOpen, setRecordOpen] = useState(false)
  const [notice, setNotice] = useState<string | null>(null)
  const [cloning, setCloning] = useState(false)
  const [exporting, setExporting] = useState(false)
  const jobs = useJobs()
  // ?use=clipboard|file|type (or any value) opens the secret picker.
  const search = useSearch()
  const [using, setUsing] = useState<SecretUseAction | 'default' | null>(() => {
    const asked = new URLSearchParams(search).get('use')
    return asked === null ? null : asked === 'clipboard' || asked === 'file' || asked === 'type' ? asked : 'default'
  })
  const tabList = useTabFocus(tab, b !== undefined)
  // The terminal takes the focus after a page load and a click on its tab, for as long as that address
  // shows. It does not after a key, Back or Forward.
  const [opened, setOpened] = useState<{ tab?: string } | null>(() => (openedByHistory() ? null : { tab: rawTab }))
  if (opened && opened.tab !== rawTab) setOpened(null)
  const openTab = (next: Tab, byKey = false) => {
    setOpened(byKey ? null : { tab: next === tab ? rawTab : next })
    if (next !== tab) navigate(denHref(nodeRef, denId, next))
  }

  const act = async (fn: () => Promise<Den>) => {
    setBusy(true)
    setActionError(null)
    try {
      const next = await fn()
      den.mutate(() => next)
      den.reload()
    } catch (err) {
      setActionError(err)
    } finally {
      setBusy(false)
    }
  }

  const startWith = async (fn: () => Promise<Den>) => {
    userEnded.current = false
    setStarting(true)
    setActionError(null)
    try {
      const next = await fn()
      if (!userEnded.current) den.mutate(() => next)
      den.reload()
    } catch (err) {
      // After Stop, the node says that the stop ended the start: the user knows it.
      if (!userEnded.current) setActionError(err)
    } finally {
      setStarting(false)
    }
  }

  const onTabKey = (e: KeyboardEvent) => {
    const next = tabForKey(e, tabs, tab)
    if (next) openTab(next, true)
  }

  const nodeHref = `/nodes/${encodeURIComponent(nodeId)}`
  const summary = nodes.data?.find((n) => (n.ref || n.id) === nodeRef)
  const nodeName = summary?.name ?? nodeId
  const nr = useNodeRelay(summary)
  const running = b?.state === 'running'
  const failed = b?.state === 'error'
  const mayUse = can(b?.allowed, 'use')
  const mayDelete = can(b?.allowed, 'delete')
  const mayManage = can(b?.allowed, 'manage')
  const onlyView = viewOnly(b?.allowed)
  const desktop = b?.kind === 'desktop'
  // While a clone job copies this den, the node refuses Start, Stop and Delete.
  const copying = b?.clone?.role === 'source'
  const copyingReason = 'Wait until the copy for the clone ends'
  const cloneable = summary !== undefined && hasFeature(summary, 'clone')
  const exportable = summary !== undefined && hasFeature(summary, 'den_archive')
  // Restart and Delete when stopped: node feature delete_on_stop. While the node list loads, wait.
  const withDeleteOnStop = summary !== undefined && hasFeature(summary, 'delete_on_stop')
  const temporary = !!b?.delete_on_stop
  const noKeep = b && keepBlocked(b)
  /** Stops the den; one with delete_on_stop is gone after it. */
  const stop = async () => {
    userEnded.current = true
    setBusy(true)
    setActionError(null)
    try {
      const next = await client.stopDen(nodeId, denId)
      if (next.deleted) {
        void reloadMe().catch(() => {})
        navigate('/dens')
        return
      }
      den.mutate(() => next)
      den.reload()
    } catch (err) {
      userEnded.current = false // the start goes on
      setActionError(err)
    } finally {
      setBusy(false)
    }
  }
  const restart = () =>
    startWith(async () => {
      if (withDeleteOnStop) return client.restartDen(nodeId, denId)
      const stopped = await client.stopDen(nodeId, denId)
      return userEnded.current ? stopped : client.startDen(nodeId, denId)
    })
  const setTemporary = (on: boolean) => act(() => client.updateDen(nodeId, denId, { delete_on_stop: on }))
  // A node older than the recording API never gets its calls; while the node list loads, wait.
  const recordable = summary !== undefined && hasFeature(summary, 'record')
  const mayRecord = desktop && recordable && mayUse
  const recordings = useDenRecordings(nodeId, b, mayRecord)
  const recIndicator = (
    <RecIndicator
      nodeRef={nodeId}
      running={recordings.running}
      onStopped={() => {
        recordings.reload()
        den.reload()
      }}
      onError={setActionError}
    />
  )

  return (
    <div className="page den-page">
      <nav aria-label="Breadcrumb" className="crumbs">
        <Link href="/dens">Dens</Link> <span aria-hidden="true">/</span> <span>{b?.name ?? denId}</span>
        <span className="muted small crumb-node">
          {' '}
          on <Link href={nodeHref}>{nodeName}</Link>
          {summary?.team_name && ` · ${summary.team_name}`}
        </span>
      </nav>

      {!b && den.loading && <p className="muted">Loading den…</p>}
      {!b && <ErrorNote error={den.error} onRetry={den.reload} />}

      {b && (
        <MicrophoneProvider key={`${nodeId}/${denId}`} nodeId={nodeId} den={b}>
          <div className="page-head">
            <div className="den-head">
              <h1 className="with-icon">
                <KindIcon kind={b.kind} size={22} /> {b.name} <StateBadge state={b.state} label={denStateLabel(b)} title={b.error} />
                <PublicBadge nodeId={nodeId} denId={b.id} />
                <TemporaryBadge on={temporary} />
                {recordings.running.length > 0 && <RecMark />}
              </h1>
              <p className="muted small">
                <span className="mono">{b.id}</span> · {b.image} · {denResources(b.resources)}
                {b.display && ` · ${b.display.width}×${b.display.height}`} · created {relativeTime(b.created_at)}
                {b.created_by && ` by ${b.created_by.name || b.created_by.email}`}
              </p>
              <div className="chips" aria-label="Runtime">
                <span className="chip">{engineName(b.engine)}</span>
                <span className="chip">{isolationName(b.isolation)}</span>
              </div>
              {b.state === 'creating' && b.progress && <MiniProgress label={`Creating ${b.name}`} progress={b.progress} />}
              {withDeleteOnStop && (
                <label className="inline-field small delete-on-stop-switch">
                  <input
                    type="checkbox"
                    role="switch"
                    checked={temporary}
                    aria-checked={temporary}
                    disabled={busy || !mayManage || (temporary ? !!noKeep : starting || !running || !mayDelete || copying)}
                    title={
                      !mayManage
                        ? notAllowed('manage', 'den')
                        : temporary
                          ? noKeep
                          : !mayDelete
                            ? notAllowed('delete', 'den')
                            : !running
                              ? 'Start the den first: a stopped den would be deleted at once'
                              : copying
                                ? copyingReason
                                : undefined
                    }
                    onChange={(e) => void setTemporary(e.target.checked)}
                  />
                  <span>Delete when stopped</span>
                </label>
              )}
              {nr && (
                <TagEditor
                  label={`Tags of ${b.name}`}
                  tags={b.tags ?? []}
                  onSave={
                    mayManage
                      ? async (tags) => {
                          const next = await nr.relay.updateDen(nr.team, summary!.id, b.id, { tags })
                          den.mutate((prev) => (prev ? { ...prev, tags: next.tags ?? tags } : prev))
                          den.reload()
                        }
                      : undefined
                  }
                  disabledReason={mayManage ? undefined : notAllowed('manage', 'den')}
                />
              )}
              <DenSecrets
                den={b}
                node={summary}
                nodeRef={nodeRef}
                mayManage={mayManage}
                onSaved={(next) => {
                  den.mutate((prev) => (prev ? { ...prev, secrets: next.secrets, secrets_by: next.secrets_by } : next))
                  den.reload()
                }}
              />
            </div>
            <div className="actions start den-actions">
              <button
                type="button"
                className="btn"
                disabled={!mayUse}
                title={mayUse ? 'Put a team secret into this den' : notAllowed('use', 'den')}
                onClick={() => setUsing('default')}
              >
                <KeyIcon /> Secrets
              </button>
              {desktop && (
                <ScreenshotMenu
                  nodeRef={nodeId}
                  den={b}
                  saveOnNode={mayRecord}
                  disabled={!running}
                  onNotice={setNotice}
                  onError={setActionError}
                />
              )}
              {desktop && mayUse && summary && !recordable && <NeedsUpgrade node={summary} feature="record" onStarted={nodes.reload} />}
              {mayRecord && (
                <button
                  type="button"
                  className="btn record-button"
                  disabled={!running}
                  title={running ? undefined : 'Start the den first'}
                  onClick={() => setRecordOpen(true)}
                >
                  <span className="rec-dot" aria-hidden="true" /> Record
                </button>
              )}
              {startable(b) && (
                <button
                  type="button"
                  className="btn primary"
                  disabled={busy || starting || !mayUse || copying}
                  title={
                    !mayUse
                      ? notAllowed('use', 'den')
                      : copying
                        ? copyingReason
                        : failed
                          ? 'Start or wait again; running programs continue'
                          : undefined
                  }
                  onClick={() => void startWith(() => client.startDen(nodeId, denId))}
                >
                  Start
                </button>
              )}
              {(running || failed) && withDeleteOnStop && (
                <button
                  type="button"
                  className="btn"
                  disabled={busy || starting || !mayUse || recordings.running.length > 0 || copying}
                  title={
                    !mayUse
                      ? notAllowed('use', 'den')
                      : recordings.running.length > 0
                        ? 'Stop the recording first'
                        : copying
                          ? copyingReason
                          : temporary
                            ? 'Stop and start again; if the den does not start, it is deleted'
                            : failed
                              ? 'Stop and start again; running programs end'
                              : 'Stop and start again; the den stays'
                  }
                  onClick={() => void restart()}
                >
                  Restart
                </button>
              )}
              {(b.state !== 'stopped' || starting) && (
                <button
                  type="button"
                  className="btn"
                  disabled={busy || b.state === 'creating' || !mayUse || copying}
                  title={!mayUse ? notAllowed('use', 'den') : copying ? copyingReason : undefined}
                  onClick={() => (recordings.running.length > 0 || temporary ? setStoppingRec(true) : void stop())}
                >
                  Stop
                </button>
              )}
              {mayUse && summary && !cloneable ? (
                <NeedsUpgrade node={summary} feature="clone" onStarted={nodes.reload} />
              ) : (
                <button
                  type="button"
                  className="btn"
                  disabled={busy || starting || !mayUse || !summary || copying || b.state === 'creating'}
                  title={
                    !mayUse
                      ? notAllowed('use', 'den')
                      : copying
                        ? 'A clone job copies this den now'
                        : 'Copy this den to a new den on this node, another runtime or another node'
                  }
                  onClick={() => setCloning(true)}
                >
                  Clone…
                </button>
              )}
              {mayManage && summary && !exportable ? (
                <NeedsUpgrade node={summary} feature="den_archive" onStarted={nodes.reload} />
              ) : (
                <button
                  type="button"
                  className="btn"
                  disabled={busy || starting || !mayManage || !summary || copying || b.state === 'creating'}
                  title={
                    !mayManage
                      ? notAllowed('manage', 'den')
                      : copying
                        ? copyingReason
                        : 'Save this den to one archive file that any node can import'
                  }
                  onClick={() => setExporting(true)}
                >
                  Export…
                </button>
              )}
              <button
                type="button"
                className="btn ghost danger-text"
                disabled={busy || !mayDelete || copying}
                title={!mayDelete ? notAllowed('delete', 'den') : copying ? copyingReason : undefined}
                onClick={() => setDeleting(true)}
              >
                Delete
              </button>
            </div>
          </div>

          {onlyView && (
            <div className="callout" role="note">
              <div>
                <strong>View only.</strong>{' '}
                {b.kind === 'desktop'
                  ? 'You can watch the display, take screenshots and read logs. The display sends no input.'
                  : 'You can see this den and read its logs.'}{' '}
                Your role or the team rules do not give you "use" on this den.
              </div>
            </div>
          )}
          {b.state === 'error' && b.error && (
            <div className="callout error" role="alert">
              {b.error}
            </div>
          )}
          {b.state === 'stopped' && b.error && (
            <div className="callout warn" role="status">
              {b.error}
            </div>
          )}
          {running && b.restart_needed && (
            <div className="callout warn" role="status">
              <span>{b.restart_needed}</span>
              <button
                type="button"
                className="btn small"
                disabled={busy || starting || !mayUse || recordings.running.length > 0 || copying}
                title={!mayUse ? notAllowed('use', 'den') : recordings.running.length > 0 ? 'Stop the recording first' : copying ? copyingReason : undefined}
                onClick={() => void restart()}
              >
                Restart
              </button>
            </div>
          )}
          {temporary && (
            <div className="callout warn" role="note" data-testid="temporary-note">
              <span>
                <strong>Temporary.</strong> This den is deleted with its files when it stops: Stop, the end of its main
                program, or a stop of the runtime or the computer. Restart keeps it, but deletes it if it does not start
                again.
              </span>
              <button
                type="button"
                className="btn small"
                disabled={busy || !mayManage || !!noKeep}
                title={mayManage ? noKeep : notAllowed('manage', 'den')}
                onClick={() => void setTemporary(false)}
              >
                Keep this den
              </button>
            </div>
          )}
          {/* Keep the last data visible; a failed refresh only shows a note. */}
          <ErrorNote error={actionError ?? den.error} />
          <CloneStatus den={b} nodeRef={nodeRef} nodes={nodes.data} />
          {notice && (
            <div className="callout ok" role="status">
              {notice}
              <button type="button" className="btn ghost icon small" aria-label="Close" onClick={() => setNotice(null)}>
                ×
              </button>
            </div>
          )}
          {recordings.running.length > 0 && <div className="rec-bar">{recIndicator}</div>}

          <div ref={tabList} role="tablist" aria-label="Den views" className="tabs" onKeyDown={onTabKey}>
            {tabs.map((t) => (
              <button
                key={t}
                type="button"
                role="tab"
                id={`tab-${t}`}
                aria-selected={tab === t}
                aria-controls={`panel-${t}`}
                tabIndex={tab === t ? 0 : -1}
                className={tab === t ? 'tab active' : 'tab'}
                aria-disabled={t === 'files' && !mayUse ? true : undefined}
                title={t === 'files' && !mayUse ? notAllowed('use', 'den') : undefined}
                onClick={() => openTab(t)}
              >
                {TAB_LABELS[t]}
                {t === 'recordings' && recordings.running.length > 0 && <span className="rec-dot" aria-label="Recording" />}
              </button>
            ))}
          </div>

          {tabs.map((t) => (
            <section
              key={t}
              role="tabpanel"
              id={`panel-${t}`}
              aria-labelledby={`tab-${t}`}
              hidden={tab !== t}
              className={`panel panel-${t}`}
            >
              {visited.has(t) && (
                <TabBody
                  tab={t}
                  den={b}
                  active={tab === t}
                  focusRequest={opened}
                  nodeId={nodeId}
                  node={summary}
                  mayUse={mayUse}
                  mayManage={mayManage}
                  onSecrets={mayUse ? () => setUsing('clipboard') : undefined}
                  onOpenTab={openTab}
                />
              )}
            </section>
          ))}
        </MicrophoneProvider>
      )}

      <DeleteDenDialog
        open={deleting}
        nodeId={nodeId}
        den={b}
        onClose={() => setDeleting(false)}
        onDeleted={() => {
          void reloadMe().catch(() => {})
          navigate('/dens')
        }}
      />

      <ConfirmDialog
        open={stoppingRec}
        title={temporary ? 'Stop and delete den' : 'Stop den'}
        confirmLabel={temporary ? 'Stop and delete' : 'Stop den'}
        danger
        onClose={() => setStoppingRec(false)}
        onConfirm={async () => {
          setStoppingRec(false)
          await stop()
          recordings.reload()
        }}
      >
        {temporary ? (
          <p>
            <strong>{b?.name}</strong> is deleted when it stops (Delete when stopped). Its container and all files in it
            are removed. You cannot undo this.{recordings.running.length > 0 && ' The recording ends.'}
          </p>
        ) : (
          <p>A recording runs. Stop the den and end the recording?</p>
        )}
      </ConfirmDialog>

      {b && (
        <SecretUseDialog
          open={using !== null}
          den={b}
          node={summary}
          nodeRef={nodeRef}
          action={using === 'default' || using === null ? undefined : using}
          onClose={() => setUsing(null)}
        />
      )}

      {b && mayRecord && (
        <RecordDialog
          open={recordOpen}
          nodeRef={nodeId}
          den={b}
          onClose={() => setRecordOpen(false)}
          onStarted={() => {
            recordings.reload()
            den.reload()
          }}
        />
      )}

      {b && (
        <ExportDenDialog
          open={exporting}
          den={b}
          nodeRef={nodeRef}
          onClose={() => setExporting(false)}
          onExported={(text) => {
            setNotice(text)
            den.reload()
          }}
        />
      )}

      {b && summary && (
        <CloneDenDialog
          open={cloning}
          den={b}
          node={summary}
          nodes={nodes.data ?? []}
          onClose={() => setCloning(false)}
          onCloned={(res) => {
            jobs?.add(nodeRef, [res.job])
            openJobsPanel()
            den.reload()
          }}
        />
      )}
    </div>
  )
}

interface TabBodyProps {
  tab: Tab
  den: Den
  active: boolean
  /** A page load or a click showed the tab: the terminal takes the focus. */
  focusRequest: object | null
  nodeId: string
  node: NodeSummary | undefined
  mayUse: boolean
  mayManage: boolean
  /** Opens the secret picker on the clipboard action (Display toolbar). */
  onSecrets?: () => void
  /** Shows another tab (the Activity session view opens Recordings). */
  onOpenTab: (tab: Tab) => void
}

function TabBody({ tab, den, active, focusRequest, nodeId, node, mayUse, mayManage, onSecrets, onOpenTab }: TabBodyProps) {
  if (!mayUse && (tab === 'terminal' || tab === 'files' || tab === 'exec')) {
    return (
      <div className="empty card">
        <p className="muted">{notAllowed('use', 'den')}</p>
      </div>
    )
  }
  const needsRunning = tab === 'display' || tab === 'terminal' || tab === 'files' || tab === 'exec'
  if (needsRunning && den.state !== 'running') {
    return (
      <div className="empty card">
        <p className="muted">
          {den.state === 'creating'
            ? 'The den is starting. This view opens when it runs.'
            : den.engine_other
              ? `The ${TAB_LABELS[tab].toLowerCase()} view needs the engine of this den.`
              : `${startable(den) ? 'Start' : 'Restart'} the den to use the ${TAB_LABELS[tab].toLowerCase()} view.`}
        </p>
      </div>
    )
  }
  switch (tab) {
    case 'display':
      return <VncViewer nodeId={nodeId} den={den} forceViewOnly={!mayUse} onSecrets={onSecrets} />
    case 'terminal':
      return <TerminalView nodeId={nodeId} denId={den.id} active={active} focusRequest={focusRequest} />
    case 'files':
      return <FilesPanel nodeId={nodeId} denId={den.id} mayUse={mayUse} mayManage={mayManage} />
    case 'activity':
      return (
        <ActivityTab
          nodeId={nodeId}
          den={den}
          node={node}
          active={active}
          mayManage={mayManage}
          onOpenRecordings={den.kind === 'desktop' ? () => onOpenTab('recordings') : undefined}
        />
      )
    case 'logs':
      return <LogsPanel nodeId={nodeId} denId={den.id} active={active} />
    case 'exec':
      return <ExecPanel nodeId={nodeId} denId={den.id} />
    case 'ports':
      return <PortsTab nodeId={nodeId} den={den} active={active} mayUse={mayUse} />
    case 'recordings':
      return <RecordingsTab nodeId={nodeId} den={den} node={node} active={active} mayUse={mayUse} />
    case 'usage':
      // Unmounted while hidden: the live values poll only while the tab shows.
      return active ? <UsageTab nodeId={nodeId} den={den} node={node} mayUse={mayUse} /> : null
  }
}
