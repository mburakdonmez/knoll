import { useCallback, useEffect, useMemo, useRef, useState, type DragEvent, type KeyboardEvent, type MouseEvent, type ReactNode } from 'react'
import { isApiError } from '../../api/client'
import {
  archiveResponse,
  copyPath,
  deletePaths,
  diskUsage,
  downloadFilesToLocal,
  fileResponse,
  fsDetail,
  listDir,
  makeDir,
  movePath,
  statPath,
  writeFile,
  type ArchiveFormat,
  type FileEntry,
  type FsTarget,
  type MoveRequest,
} from '../../api/fs'
import { saveDialog } from '../../api/recording'
import { useApp } from '../../app-context'
import { ConfirmDialog } from '../../components/ConfirmDialog'
import { ErrorNote } from '../../components/ErrorNote'
import { Menu } from '../../components/Menu'
import { usePoll } from '../../hooks/usePoll'
import { notAllowed } from '../../lib/allowed'
import { hasFeature } from '../../lib/features'
import { isDesktopApp } from '../../lib/shell'
import { NeedsUpgrade } from '../../components/fleet/Upgrade'
import { ContextMenu, type MenuAction } from './files/ContextMenu'
import { DetailsDialog } from './files/DetailsDialog'
import { saveDownload } from './files/download'
import { FileTable, type FolderSize } from './files/FileTable'
import { fileSize, isDirLike, sortEntries, type Sort, type SortKey } from './files/format'
import {
  BackIcon,
  CopyIcon,
  DownloadIcon,
  EyeIcon,
  HomeIcon,
  InfoIcon,
  LinkIcon,
  NewFileIcon,
  NewFolderIcon,
  OpenIcon,
  PasteIcon,
  RefreshIcon,
  RenameIcon,
  RootIcon,
  TrashIcon,
  UpIcon,
  UploadFolderIcon,
  UploadIcon,
} from './files/icons'
import { NameDialog } from './files/NameDialog'
import { PathBar } from './files/PathBar'
import { baseName, copyName, HOME, isInside, joinPath, parentPath } from './files/paths'
import { dragHasFiles, pickedFromDrop, pickedFromInput, type Picked } from './files/picked'
import { PreviewDialog } from './files/PreviewDialog'
import { UploadTray } from './files/UploadTray'
import { useUploads } from './files/useUploads'

/** Drag data of rows of this list: a JSON array of absolute paths. */
const ROWS_DRAG = 'application/x-knoll-paths'

interface FilesPanelProps {
  nodeId: string
  denId: string
  mayUse: boolean
  mayManage: boolean
}

export function FilesPanel(props: FilesPanelProps) {
  if (!props.mayUse) {
    return (
      <div className="empty card">
        <p className="muted">{notAllowed('use', 'den')}</p>
      </div>
    )
  }
  return <FilesGate {...props} />
}

/** A node older than the file API gets the upgrade chip, never the fs calls. */
function FilesGate(props: FilesPanelProps) {
  const { client } = useApp()
  const nodes = usePoll((signal) => client.nodes(signal), 0, 'nodes')
  const node = nodes.data?.find((n) => (n.ref || n.id) === props.nodeId)
  if (nodes.loading && !nodes.data) return <p className="muted">Loading files…</p>
  if (node && !hasFeature(node, 'fs')) {
    return (
      <div className="callout" role="note">
        <p>The file browser needs a newer Knoll on {node.name}.</p>
        <NeedsUpgrade node={node} feature="fs" onStarted={nodes.reload} />
      </div>
    )
  }
  return <FileBrowser {...props} />
}

type DialogState =
  | { kind: 'preview' | 'details'; path: string; entry: FileEntry; target: FsTarget }
  | { kind: 'folder' | 'file' }
  | { kind: 'rename'; entry: FileEntry }
  | { kind: 'delete'; names: string[] }
  | { kind: 'overwrite'; pairs: MoveRequest[]; copy: boolean; target: FsTarget }

interface Clip {
  dir: string
  items: { name: string; dir: boolean }[]
}

interface Failure {
  error: unknown
  /** The action again, with another target: "Retry as root". */
  retry?: (t: FsTarget) => Promise<void>
}

function FileBrowser({ nodeId, denId, mayManage }: FilesPanelProps) {
  const { client } = useApp()
  const [path, setPath] = useState(HOME)
  const [back, setBack] = useState<string[]>([])
  const [hidden, setHidden] = useState(false)
  const [filter, setFilter] = useState('')
  const [sort, setSort] = useState<Sort>({ key: 'name', desc: false })
  const [asRoot, setAsRoot] = useState(false)
  const [selected, setSelected] = useState<ReadonlySet<string>>(new Set())
  const [anchor, setAnchor] = useState<string | null>(null)
  const [cursor, setCursor] = useState<string | null>(null)
  const [failure, setFailure] = useState<Failure | null>(null)
  const [notice, setNotice] = useState('')
  const [dialog, setDialog] = useState<DialogState | null>(null)
  const [menu, setMenu] = useState<{ x: number; y: number; name: string | null } | null>(null)
  const [clip, setClip] = useState<Clip | null>(null)
  const [sizes, setSizes] = useState<ReadonlyMap<string, FolderSize>>(new Map())
  const [pathDraft, setPathDraft] = useState<string | null>(null)
  const gridRef = useRef<HTMLTableElement>(null)
  // Hidden upload inputs; state, not refs, because the menu actions are built during render.
  const [fileInput, setFileInput] = useState<HTMLInputElement | null>(null)
  const [folderInput, setFolderInput] = useState<HTMLInputElement | null>(null)
  const folderInputRef = useCallback((el: HTMLInputElement | null) => {
    el?.setAttribute('webkitdirectory', '')
    setFolderInput(el)
  }, [])

  const target = useMemo<FsTarget>(() => ({ nodeId, denId, asRoot }), [nodeId, denId, asRoot])
  const list = usePoll(
    (signal) => listDir(client, target, path, hidden, signal),
    0,
    `fs:${nodeId}:${denId}:${path}:${hidden ? 1 : 0}:${asRoot ? 1 : 0}`,
  )
  const reload = list.reload

  // Many uploads finish close together: reload the list once after them.
  const reloadTimer = useRef<number | undefined>(undefined)
  const reloadSoon = useCallback(() => {
    window.clearTimeout(reloadTimer.current)
    reloadTimer.current = window.setTimeout(reload, 300)
  }, [reload])
  useEffect(() => () => window.clearTimeout(reloadTimer.current), [])
  const uploads = useUploads(client, (dir) => {
    if (isInside(dir, path)) reloadSoon()
  })

  const entries = list.data?.entries
  const visible = useMemo(() => {
    const f = filter.trim().toLowerCase()
    const all = entries ?? []
    return sortEntries(f ? all.filter((e) => e.name.toLowerCase().includes(f)) : all, sort)
  }, [entries, filter, sort])
  const sel = visible.filter((e) => selected.has(e.name))
  const one = sel.length === 1 ? sel[0] : null
  const full = (e: FileEntry | string) => joinPath(path, typeof e === 'string' ? e : e.name)

  // Actions

  /** Runs an action; a failure shows a note, and a permission failure offers "Retry as root". */
  const run = useCallback(
    async (fn: (t: FsTarget) => Promise<void>, t: FsTarget = target, refresh = true) => {
      setFailure(null)
      try {
        await fn(t)
      } catch (error) {
        if (!(error instanceof DOMException && error.name === 'AbortError')) setFailure({ error, retry: fn })
      } finally {
        if (refresh) reload()
      }
    },
    [target, reload],
  )

  /** Runs an action from a dialog: a permission failure closes the dialog and shows the note; other errors stay in the dialog. */
  const inDialog = async (fn: (t: FsTarget) => Promise<void>) => {
    setFailure(null)
    try {
      await fn(target)
    } catch (error) {
      if (fsDetail(error) !== 'permission_denied') throw error
      setFailure({ error, retry: fn })
    } finally {
      reload()
    }
  }

  const retryAsRoot = () => {
    const f = failure
    setAsRoot(true)
    setFailure(null)
    if (f?.retry) void run(f.retry, { ...target, asRoot: true })
  }

  const clearSelection = () => {
    setSelected(new Set())
    setAnchor(null)
    setCursor(null)
  }

  const selectOnly = (name: string) => {
    setSelected(new Set([name]))
    setAnchor(name)
    setCursor(name)
  }

  const go = (to: string, select?: string) => {
    setPathDraft(null)
    setFailure(null)
    setNotice('')
    setFilter('')
    if (select) selectOnly(select)
    else clearSelection()
    if (to === path) {
      reload()
      return
    }
    setBack((b) => [...b, path].slice(-50))
    setPath(to)
  }

  const goBack = () => {
    const prev = back[back.length - 1]
    if (prev === undefined) return
    setBack(back.slice(0, -1))
    setPath(prev)
    clearSelection()
    setFilter('')
    setFailure(null)
  }

  const goUp = () => {
    if (path !== '/') go(parentPath(path), baseName(path))
  }

  const open = (e: FileEntry) => {
    if (isDirLike(e)) go(full(e))
    else setDialog({ kind: 'preview', path: full(e), entry: e, target })
  }

  const download = (items: FileEntry[], format: ArchiveFormat = 'tar.gz') => {
    if (items.length === 0) return
    const single = items.length === 1 && !isDirLike(items[0])
    const name = single ? items[0].name : `${items.length === 1 ? items[0].name : baseName(path) === '/' ? 'files' : baseName(path)}.${format}`
    const paths = items.map(full)
    void run(
      async (t) => {
        if (isDesktopApp()) {
          // The webview cannot save a browser download: the app asks where, and its hub writes the file.
          const res = await saveDialog(client, { title: 'Download', default_name: name })
          if (res) {
            if (res.canceled || !res.path) return
            setNotice(`Downloading ${name}…`)
            const saved = await downloadFilesToLocal(client, t, paths, res.path, single ? undefined : format)
            setNotice(`Saved: ${saved.path}`)
            return
          }
          // 404: no save dialog on this server; fall back to the browser download.
        }
        setNotice(`Downloading ${name}…`)
        const saved = await saveDownload(name, () => (single ? fileResponse(client, t, paths[0]) : archiveResponse(client, t, paths, format)))
        setNotice(saved ? `Downloaded ${name}.` : '')
      },
      target,
      false,
    )
  }

  const transfer = (pairs: MoveRequest[], copy: boolean) => {
    if (pairs.length === 0) return
    void run(async (t) => {
      const conflicts: MoveRequest[] = []
      for (const p of pairs) {
        try {
          await (copy ? copyPath : movePath)(client, t, p)
        } catch (err) {
          if (fsDetail(err) !== 'exists') throw err
          conflicts.push(p)
        }
      }
      if (conflicts.length > 0) setDialog({ kind: 'overwrite', pairs: conflicts, copy, target: t })
      else setNotice(`${copy ? 'Copied' : 'Moved'} ${pairs.length === 1 ? baseName(pairs[0].from) : `${pairs.length} items`}.`)
    })
  }

  /** Moves absolute paths into a folder. Moves into the same folder or into itself are skipped. */
  const moveInto = (dir: string, paths: string[]) => {
    transfer(
      paths.filter((p) => parentPath(p) !== dir && !isInside(dir, p)).map((p) => ({ from: p, to: joinPath(dir, baseName(p)) })),
      false,
    )
  }

  const copySelection = () => {
    if (sel.length === 0) return
    setClip({ dir: path, items: sel.map((e) => ({ name: e.name, dir: isDirLike(e) })) })
    setNotice(`${sel.length === 1 ? sel[0].name : `${sel.length} items`} copied. Open a folder and press Ctrl+V.`)
  }

  const paste = () => {
    if (!clip) return
    const taken = new Set((entries ?? []).map((e) => e.name))
    const pairs: MoveRequest[] = []
    for (const it of clip.items) {
      const from = joinPath(clip.dir, it.name)
      if (it.dir && isInside(path, from)) continue
      const name = clip.dir === path ? copyName(it.name, it.dir, taken) : it.name
      taken.add(name)
      pairs.push({ from, to: joinPath(path, name) })
    }
    if (pairs.length === 0) setNotice('A folder cannot go into itself.')
    transfer(pairs, true)
  }

  const copyPathText = (p: string) => {
    if (!navigator.clipboard) return
    navigator.clipboard.writeText(p).then(
      () => setNotice('Path copied.'),
      () => setNotice(''),
    )
  }

  const startUpload = (dir: string, picked: Picked) => {
    if (picked.files.length === 0 && picked.emptyDirs.length === 0) return
    void run(
      async (t) => {
        for (const d of picked.emptyDirs) {
          try {
            await makeDir(client, t, joinPath(dir, d))
          } catch (err) {
            if (fsDetail(err) !== 'exists') throw err
          }
        }
        uploads.add(
          picked.files.map((f) => ({ path: joinPath(dir, f.rel), file: f.file })),
          t,
        )
      },
      target,
      picked.emptyDirs.length > 0,
    )
  }

  const folderSize = (p: string) => {
    setSizes((m) => new Map(m).set(p, 'busy'))
    diskUsage(client, target, p).then(
      (du) => setSizes((m) => new Map(m).set(p, du)),
      () => setSizes((m) => new Map(m).set(p, 'failed')),
    )
  }

  const askDelete = () => {
    if (sel.length > 0) setDialog({ kind: 'delete', names: sel.map((e) => e.name) })
  }
  const askRename = () => {
    if (one) setDialog({ kind: 'rename', entry: one })
  }
  const showDetails = (e: FileEntry) => setDialog({ kind: 'details', path: full(e), entry: e, target })

  // Selection and keys

  const selectRange = (from: string, to: string) => {
    const a = visible.findIndex((e) => e.name === from)
    const b = visible.findIndex((e) => e.name === to)
    if (a < 0 || b < 0) return selectOnly(to)
    const [lo, hi] = a < b ? [a, b] : [b, a]
    setSelected(new Set(visible.slice(lo, hi + 1).map((e) => e.name)))
    setCursor(to)
  }

  const onRowClick = (name: string, e: MouseEvent) => {
    gridRef.current?.focus()
    if (e.shiftKey && anchor) selectRange(anchor, name)
    else if (e.ctrlKey || e.metaKey) {
      const next = new Set(selected)
      if (next.has(name)) next.delete(name)
      else next.add(name)
      setSelected(next)
      setAnchor(name)
      setCursor(name)
    } else selectOnly(name)
  }

  const onKeyDown = (e: KeyboardEvent) => {
    if (e.altKey) return // a key of the browser, for example Alt+Home, or AltGr
    const mod = e.ctrlKey || e.metaKey
    const idx = cursor === null ? -1 : visible.findIndex((x) => x.name === cursor)
    const moveTo = (i: number) => {
      if (visible.length === 0) return
      const name = visible[Math.max(0, Math.min(visible.length - 1, i))].name
      if (e.shiftKey) selectRange(anchor ?? cursor ?? name, name)
      else if (mod) setCursor(name)
      else selectOnly(name)
    }
    const key = e.key.length === 1 ? e.key.toLowerCase() : e.key
    if (key === 'ArrowDown') moveTo(idx + 1)
    else if (key === 'ArrowUp') moveTo(idx < 0 ? visible.length - 1 : idx - 1)
    else if (key === 'Home') moveTo(0)
    else if (key === 'End') moveTo(visible.length - 1)
    else if (key === 'PageDown') moveTo(idx + 10)
    else if (key === 'PageUp') moveTo(idx - 10)
    else if (key === 'Enter') {
      const e2 = visible[idx] ?? one
      if (e2) open(e2)
    } else if (key === 'Backspace') goUp()
    else if (key === 'Delete') askDelete()
    else if (key === 'F2') askRename()
    else if (key === 'Escape') clearSelection()
    else if (key === ' ' && idx >= 0) {
      const name = visible[idx].name
      const next = new Set(mod ? selected : [])
      if (mod && next.has(name)) next.delete(name)
      else next.add(name)
      setSelected(next)
      setAnchor(name)
    } else if (mod && key === 'a') {
      setSelected(new Set(visible.map((x) => x.name)))
    } else if (mod && key === 'c') copySelection()
    else if (mod && key === 'v') paste()
    else if (mod && key === 'l') setPathDraft(path)
    else return
    e.preventDefault()
  }

  // Drag and drop

  const isUpload = (e: DragEvent) => dragHasFiles(e.dataTransfer) && !e.dataTransfer.types.includes(ROWS_DRAG)
  const canDrop = (e: DragEvent) => e.dataTransfer.types.includes(ROWS_DRAG) || dragHasFiles(e.dataTransfer)

  const onDrop = (dir: string, e: DragEvent) => {
    const rows = e.dataTransfer.getData(ROWS_DRAG)
    if (rows) {
      moveInto(dir, JSON.parse(rows) as string[])
      return
    }
    if (!dragHasFiles(e.dataTransfer)) return
    pickedFromDrop(e.dataTransfer).then(
      (picked) => startUpload(dir, picked),
      (error: unknown) => setFailure({ error }),
    )
  }

  const onRowDragStart = (name: string, e: DragEvent) => {
    let names = [...selected]
    if (!selected.has(name)) {
      selectOnly(name)
      names = [name]
    }
    const paths = names.map((n) => joinPath(path, n))
    e.dataTransfer.setData(ROWS_DRAG, JSON.stringify(paths))
    e.dataTransfer.setData('text/plain', paths.join('\n'))
    e.dataTransfer.effectAllowed = 'move'
  }

  // Context menu

  const closeMenu = useCallback(() => setMenu(null), [])
  const onContextMenu = (e: MouseEvent, name: string | null) => {
    e.preventDefault()
    if (name && !selected.has(name)) selectOnly(name)
    setMenu({ x: e.clientX, y: e.clientY, name })
  }

  const menuActions = (): MenuAction[] => {
    if (!menu) return []
    if (menu.name === null) {
      const acts: MenuAction[] = [
        { label: 'New folder', icon: <NewFolderIcon />, run: () => setDialog({ kind: 'folder' }) },
        { label: 'New file', icon: <NewFileIcon />, run: () => setDialog({ kind: 'file' }) },
        { label: 'Upload files', icon: <UploadIcon />, run: () => fileInput?.click() },
        { label: 'Upload folder', icon: <UploadFolderIcon />, run: () => folderInput?.click() },
      ]
      if (clip) acts.push({ label: 'Paste', icon: <PasteIcon />, keys: 'Ctrl+V', run: paste })
      acts.push({ label: 'Copy folder path', icon: <LinkIcon />, run: () => copyPathText(path) })
      return acts
    }
    const items = selected.has(menu.name) ? sel : visible.filter((e) => e.name === menu.name)
    const single = items.length === 1 ? items[0] : null
    const acts: MenuAction[] = []
    if (single) acts.push({ label: 'Open', icon: <OpenIcon />, keys: 'Enter', run: () => open(single) })
    if (single && !isDirLike(single)) acts.push({ label: 'Download', icon: <DownloadIcon />, run: () => download(items) })
    else {
      acts.push({ label: 'Download .tar.gz', icon: <DownloadIcon />, run: () => download(items, 'tar.gz') })
      acts.push({ label: 'Download .zip', icon: <DownloadIcon />, run: () => download(items, 'zip') })
    }
    if (single) acts.push({ label: 'Rename', icon: <RenameIcon />, keys: 'F2', run: () => setDialog({ kind: 'rename', entry: single }) })
    acts.push({ label: 'Copy', icon: <CopyIcon />, keys: 'Ctrl+C', run: copySelection })
    if (single) acts.push({ label: 'Copy path', icon: <LinkIcon />, run: () => copyPathText(full(single)) })
    if (single) acts.push({ label: 'Details', icon: <InfoIcon />, run: () => showDetails(single) })
    acts.push({ label: 'Delete', icon: <TrashIcon />, keys: 'Del', danger: true, run: () => setDialog({ kind: 'delete', names: items.map((e) => e.name) }) })
    return acts
  }

  const onSort = (key: SortKey) => setSort((s) => (s.key === key ? { key, desc: !s.desc } : { key, desc: false }))

  const selectedBytes = sel.reduce((n, e) => n + (isDirLike(e) ? 0 : e.size), 0)
  const listError = list.error
  const shownError = failure?.error ?? listError

  return (
    <div className="fb" data-testid="file-browser">
      <div className="fb-bar">
        <ToolButton label="Back" onClick={goBack} disabled={back.length === 0}>
          <BackIcon />
        </ToolButton>
        <ToolButton label="Up" keys="Backspace" onClick={goUp} disabled={path === '/'}>
          <UpIcon />
        </ToolButton>
        <ToolButton label="Home" onClick={() => go(HOME)}>
          <HomeIcon />
        </ToolButton>
        <ToolButton label="Refresh" onClick={reload}>
          <RefreshIcon />
        </ToolButton>
        <PathBar path={path} draft={pathDraft} onDraft={setPathDraft} onNavigate={(p) => go(p)} onDrop={onDrop} canDrop={canDrop} />
        <input
          type="search"
          className="fb-filter"
          data-testid="fb-filter"
          aria-label="Filter this folder"
          placeholder="Filter"
          value={filter}
          onChange={(e) => setFilter(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === 'Escape') setFilter('')
            else if (e.key === 'ArrowDown' || e.key === 'Enter') {
              e.preventDefault()
              gridRef.current?.focus()
              if (visible[0] && !cursor) selectOnly(visible[0].name)
            }
          }}
        />
        <button
          type="button"
          className="btn ghost small fb-tool"
          data-testid="fb-hidden"
          aria-pressed={hidden}
          aria-label="Show hidden files"
          title="Show hidden files"
          onClick={() => setHidden(!hidden)}
        >
          <EyeIcon />
        </button>
        {mayManage && (
          <button
            type="button"
            className="btn small fb-root"
            data-testid="fb-as-root"
            aria-pressed={asRoot}
            title="Run file actions as root"
            onClick={() => setAsRoot(!asRoot)}
          >
            <RootIcon /> As root
          </button>
        )}
      </div>

      <div className="fb-bar fb-actions" role="toolbar" aria-label="File actions">
        <ToolButton label="Upload files" onClick={() => fileInput?.click()}>
          <UploadIcon />
        </ToolButton>
        <ToolButton label="Upload a folder" onClick={() => folderInput?.click()}>
          <UploadFolderIcon />
        </ToolButton>
        <ToolButton label="New folder" onClick={() => setDialog({ kind: 'folder' })}>
          <NewFolderIcon />
        </ToolButton>
        <ToolButton label="New file" onClick={() => setDialog({ kind: 'file' })}>
          <NewFileIcon />
        </ToolButton>
        <span className="fb-sep" aria-hidden="true" />
        <ToolButton label="Open" keys="Enter" onClick={() => one && open(one)} disabled={!one}>
          <OpenIcon />
        </ToolButton>
        {sel.length > 1 || (one && isDirLike(one)) ? (
          <Menu label={<DownloadIcon />} ariaLabel="Download as archive" className="fb-download">
            {(close) => (
              <ul className="menu-list">
                {(['tar.gz', 'zip'] as const).map((f) => (
                  <li key={f}>
                    <button
                      type="button"
                      className="menu-item"
                      onClick={() => {
                        close()
                        download(sel, f)
                      }}
                    >
                      Download .{f}
                    </button>
                  </li>
                ))}
              </ul>
            )}
          </Menu>
        ) : (
          <ToolButton label="Download" onClick={() => download(sel)} disabled={!one}>
            <DownloadIcon />
          </ToolButton>
        )}
        <ToolButton label="Rename" keys="F2" onClick={askRename} disabled={!one}>
          <RenameIcon />
        </ToolButton>
        <ToolButton label="Copy" keys="Ctrl+C" onClick={copySelection} disabled={sel.length === 0}>
          <CopyIcon />
        </ToolButton>
        <ToolButton label="Paste" keys="Ctrl+V" onClick={paste} disabled={!clip}>
          <PasteIcon />
        </ToolButton>
        <ToolButton label="Details" onClick={() => one && showDetails(one)} disabled={!one}>
          <InfoIcon />
        </ToolButton>
        <ToolButton label="Delete" keys="Del" onClick={askDelete} disabled={sel.length === 0} danger>
          <TrashIcon />
        </ToolButton>
        <span className="spacer" />
        {clip && (
          <span className="chip fb-clip" title={clip.items.map((i) => i.name).join('\n')}>
            {clip.items.length} to paste
            <button type="button" className="fb-clip-clear" aria-label="Clear the copied items" onClick={() => setClip(null)}>
              ×
            </button>
          </span>
        )}
      </div>

      {shownError !== undefined && shownError !== null && (
        <FailureNote
          error={shownError}
          canRoot={mayManage && !asRoot}
          onRetryRoot={failure ? retryAsRoot : () => setAsRoot(true)}
          onRetry={failure ? undefined : reload}
          extra={
            !failure && isApiError(listError, 'not_found') && path !== '/' ? (
              <button type="button" className="btn small" onClick={() => go('/')}>
                Open /
              </button>
            ) : undefined
          }
        />
      )}

      <FileTable
        dir={path}
        entries={visible}
        selected={selected}
        cursor={cursor}
        sort={sort}
        onSort={onSort}
        loading={list.loading}
        emptyText={filter ? 'No match.' : listError ? 'Cannot read this folder.' : 'Empty folder. Drop files here to upload.'}
        sizes={sizes}
        onFolderSize={folderSize}
        onRowClick={onRowClick}
        onOpen={(name) => {
          const e = visible.find((x) => x.name === name)
          if (e) open(e)
        }}
        onContextMenu={onContextMenu}
        onKeyDown={onKeyDown}
        onRowDragStart={onRowDragStart}
        canDrop={canDrop}
        isUpload={isUpload}
        onDrop={onDrop}
        gridRef={gridRef}
      />

      <div className="fb-statusbar muted small">
        <span data-testid="fb-count">
          {visible.length} {visible.length === 1 ? 'item' : 'items'}
          {sel.length > 0 && ` · ${sel.length} selected${selectedBytes > 0 ? ` (${fileSize(selectedBytes)})` : ''}`}
        </span>
        {asRoot && <span className="chip fb-root-chip">root</span>}
        <span className="spacer" />
        <span role="status" data-testid="fb-notice">
          {notice}
        </span>
      </div>

      <UploadTray items={uploads.items} onCancel={uploads.cancel} onCancelAll={uploads.cancelAll} onClear={uploads.clear} />

      <input
        ref={setFileInput}
        type="file"
        multiple
        hidden
        data-testid="fb-upload-input"
        onChange={(e) => {
          startUpload(path, pickedFromInput(e.target.files))
          e.target.value = ''
        }}
      />
      <input
        ref={folderInputRef}
        type="file"
        hidden
        data-testid="fb-upload-folder-input"
        onChange={(e) => {
          startUpload(path, pickedFromInput(e.target.files))
          e.target.value = ''
        }}
      />

      {menu && <ContextMenu x={menu.x} y={menu.y} actions={menuActions()} onClose={closeMenu} />}

      {dialog?.kind === 'preview' && (
        <PreviewDialog
          path={dialog.path}
          entry={dialog.entry}
          target={dialog.target}
          onDownload={() => download([dialog.entry])}
          onSaved={reload}
          onClose={() => setDialog(null)}
        />
      )}
      {dialog?.kind === 'details' && (
        <DetailsDialog
          path={dialog.path}
          entry={dialog.entry}
          target={dialog.target}
          size={sizes.get(dialog.path)}
          onFolderSize={() => folderSize(dialog.path)}
          onChanged={reload}
          onClose={() => setDialog(null)}
        />
      )}
      {(dialog?.kind === 'folder' || dialog?.kind === 'file') && (
        <NameDialog
          title={dialog.kind === 'folder' ? 'New folder' : 'New file'}
          label="Name"
          initial={dialog.kind === 'folder' ? 'new-folder' : 'new-file.txt'}
          confirmLabel="Create"
          onClose={() => setDialog((d) => (d?.kind === 'folder' || d?.kind === 'file' ? null : d))}
          onSubmit={async (name) => {
            const p = full(name)
            const kind = dialog.kind
            await inDialog(async (t) => {
              if (kind === 'folder') {
                await makeDir(client, t, p)
              } else {
                const exists = await statPath(client, t, p).then(
                  () => true,
                  (err: unknown) => {
                    if (isApiError(err, 'not_found')) return false
                    throw err
                  },
                )
                if (exists) throw new Error(`${name} exists in this folder.`)
                await writeFile(client, t, p, new Blob([]))
              }
              selectOnly(name)
            })
          }}
        />
      )}
      {dialog?.kind === 'rename' && (
        <NameDialog
          title="Rename"
          label="New name"
          initial={dialog.entry.name}
          requireChange
          confirmLabel="Rename"
          onClose={() => setDialog((d) => (d?.kind === 'rename' ? null : d))}
          onSubmit={async (name) => {
            const req = { from: full(dialog.entry), to: full(name) }
            await inDialog(async (t) => {
              try {
                await movePath(client, t, req)
                selectOnly(name)
              } catch (err) {
                if (fsDetail(err) !== 'exists') throw err
                setDialog({ kind: 'overwrite', pairs: [req], copy: false, target: t })
              }
            })
          }}
        />
      )}
      <ConfirmDialog
        open={dialog?.kind === 'delete'}
        title="Delete"
        confirmLabel="Delete"
        danger
        onClose={() => setDialog((d) => (d?.kind === 'delete' ? null : d))}
        onConfirm={async () => {
          if (dialog?.kind !== 'delete') return
          const paths = dialog.names.map(full)
          await inDialog(async (t) => {
            await deletePaths(client, t, { paths, recursive: true })
            clearSelection()
            setNotice(`Deleted ${paths.length === 1 ? baseName(paths[0]) : `${paths.length} items`}.`)
          })
        }}
      >
        {dialog?.kind === 'delete' && <DeleteList names={dialog.names} />}
      </ConfirmDialog>
      <ConfirmDialog
        open={dialog?.kind === 'overwrite'}
        title="Replace?"
        confirmLabel="Replace"
        danger
        onClose={() => setDialog((d) => (d?.kind === 'overwrite' ? null : d))}
        onConfirm={async () => {
          if (dialog?.kind !== 'overwrite') return
          const { pairs, copy, target: t } = dialog
          try {
            for (const p of pairs) await (copy ? copyPath : movePath)(client, t, { ...p, overwrite: true })
            setNotice(`Replaced ${pairs.length === 1 ? baseName(pairs[0].to) : `${pairs.length} items`}.`)
          } finally {
            reload()
          }
        }}
      >
        {dialog?.kind === 'overwrite' && (
          <div className="stack" data-testid="fb-overwrite">
            <p>These names exist in the target folder. Replace them? A replaced folder loses all its content.</p>
            <NameList names={dialog.pairs.map((p) => p.to)} />
          </div>
        )}
      </ConfirmDialog>
    </div>
  )
}

function ToolButton({
  label,
  keys,
  onClick,
  disabled,
  danger,
  children,
}: {
  label: string
  keys?: string
  onClick: () => void
  disabled?: boolean
  danger?: boolean
  children: ReactNode
}) {
  return (
    <button
      type="button"
      className={`btn ghost small fb-tool${danger ? ' danger-text' : ''}`}
      aria-label={label}
      title={keys ? `${label} (${keys})` : label}
      onClick={onClick}
      disabled={disabled}
    >
      {children}
    </button>
  )
}

function FailureNote({
  error,
  canRoot,
  onRetryRoot,
  onRetry,
  extra,
}: {
  error: unknown
  canRoot: boolean
  onRetryRoot: () => void
  onRetry?: () => void
  extra?: ReactNode
}) {
  if (fsDetail(error) === 'permission_denied') {
    return (
      <div className="callout warn" role="alert" data-testid="fb-permission">
        <div>
          <strong>No permission.</strong> The den user cannot do this.
          {!canRoot && ' Ask a team manager, or try a folder of the den user.'}
        </div>
        {canRoot && (
          <button type="button" className="btn small" onClick={onRetryRoot}>
            <RootIcon /> Retry as root
          </button>
        )}
      </div>
    )
  }
  return (
    <div className="fb-failure">
      <ErrorNote error={error} onRetry={onRetry} />
      {extra}
    </div>
  )
}

const LIST_MAX = 8

function NameList({ names }: { names: string[] }) {
  return (
    <ul className="fb-name-list mono small">
      {names.slice(0, LIST_MAX).map((n) => (
        <li key={n}>{n}</li>
      ))}
      {names.length > LIST_MAX && <li className="muted">and {names.length - LIST_MAX} more</li>}
    </ul>
  )
}

function DeleteList({ names }: { names: string[] }) {
  return (
    <div className="stack" data-testid="fb-delete-confirm">
      <p>
        Delete {names.length === 1 ? <strong>{names[0]}</strong> : <strong>{names.length} items</strong>}? Folders go with all their content. You
        cannot undo this.
      </p>
      {names.length > 1 && <NameList names={names} />}
    </div>
  )
}
