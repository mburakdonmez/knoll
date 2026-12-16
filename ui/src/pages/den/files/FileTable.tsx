import { useEffect, useId, useRef, useState, type DragEvent, type KeyboardEvent, type MouseEvent, type Ref } from 'react'
import type { DiskUsage, FileEntry } from '../../../api/fs'
import { fileSize, fullTime, isDirLike, owner, permString, shortTime, type Sort, type SortKey } from './format'
import { EntryIcon, SizeIcon } from './icons'
import { joinPath } from './paths'

export type FolderSize = DiskUsage | 'busy' | 'failed'

interface FileTableProps {
  dir: string
  /** Sorted and filtered rows. */
  entries: FileEntry[]
  selected: ReadonlySet<string>
  cursor: string | null
  sort: Sort
  onSort: (key: SortKey) => void
  loading: boolean
  emptyText: string
  sizes: ReadonlyMap<string, FolderSize>
  onFolderSize: (path: string) => void
  onRowClick: (name: string, e: MouseEvent) => void
  onOpen: (name: string) => void
  onContextMenu: (e: MouseEvent, name: string | null) => void
  onKeyDown: (e: KeyboardEvent) => void
  onRowDragStart: (name: string, e: DragEvent) => void
  /** True when a drag carries rows of this list or files from outside. */
  canDrop: (e: DragEvent) => boolean
  /** True when a drag carries files from outside: the whole list shows the drop note. */
  isUpload: (e: DragEvent) => boolean
  onDrop: (dir: string, e: DragEvent) => void
  gridRef: Ref<HTMLTableElement>
}

const COLUMNS: { key: SortKey | null; label: string; className: string }[] = [
  { key: 'name', label: 'Name', className: 'fb-col-name' },
  { key: 'size', label: 'Size', className: 'fb-col-size' },
  { key: 'mtime', label: 'Modified', className: 'fb-col-time' },
  { key: null, label: 'Permissions', className: 'fb-col-perm' },
]

export function FileTable({
  dir,
  entries,
  selected,
  cursor,
  sort,
  onSort,
  loading,
  emptyText,
  sizes,
  onFolderSize,
  onRowClick,
  onOpen,
  onContextMenu,
  onKeyDown,
  onRowDragStart,
  canDrop,
  isUpload,
  onDrop,
  gridRef,
}: FileTableProps) {
  const idBase = useId()
  const [zoneOver, setZoneOver] = useState(false)
  const [rowOver, setRowOver] = useState<string | null>(null)
  const cursorIndex = cursor === null ? -1 : entries.findIndex((e) => e.name === cursor)
  const rowId = (i: number) => `${idBase}-row-${i}`
  const wrap = useRef<HTMLDivElement>(null)

  useEffect(() => {
    if (cursorIndex < 0) return
    const row = wrap.current?.querySelector<HTMLElement>(`[data-index="${cursorIndex}"]`)
    if (row && typeof row.scrollIntoView === 'function') row.scrollIntoView({ block: 'nearest' })
  }, [cursorIndex])

  return (
    <div
      ref={wrap}
      className={`fb-drop${zoneOver ? ' dragging' : ''}`}
      data-testid="fb-drop-zone"
      onDragOver={(e) => {
        if (!canDrop(e)) return
        e.preventDefault()
        e.dataTransfer.dropEffect = isUpload(e) ? 'copy' : 'move'
        if (isUpload(e)) setZoneOver(true)
      }}
      onDragLeave={(e) => {
        if (!(e.relatedTarget instanceof Node && e.currentTarget.contains(e.relatedTarget))) setZoneOver(false)
      }}
      onDrop={(e) => {
        e.preventDefault()
        setZoneOver(false)
        setRowOver(null)
        onDrop(dir, e)
      }}
      onContextMenu={(e) => {
        if (e.target instanceof Element && e.target.closest('tr[data-name]')) return
        onContextMenu(e, null)
      }}
    >
      <table
        ref={gridRef}
        className="fb-table"
        role="grid"
        aria-label="Files"
        aria-multiselectable="true"
        aria-rowcount={entries.length + 1}
        aria-activedescendant={cursorIndex >= 0 ? rowId(cursorIndex) : undefined}
        tabIndex={0}
        onKeyDown={onKeyDown}
      >
        <thead>
          <tr>
            {COLUMNS.map((c) => {
              const active = c.key !== null && sort.key === c.key
              return (
                <th
                  key={c.label}
                  scope="col"
                  className={c.className}
                  aria-sort={active ? (sort.desc ? 'descending' : 'ascending') : undefined}
                >
                  {c.key ? (
                    <button type="button" className="fb-sort" tabIndex={-1} onClick={() => onSort(c.key!)}>
                      {c.label}
                      <span aria-hidden="true" className="fb-sort-mark">
                        {active ? (sort.desc ? '▾' : '▴') : ''}
                      </span>
                    </button>
                  ) : (
                    c.label
                  )}
                </th>
              )
            })}
          </tr>
        </thead>
        <tbody>
          {entries.map((e, i) => {
            const path = joinPath(dir, e.name)
            const folder = isDirLike(e)
            const isSel = selected.has(e.name)
            const size = sizes.get(path)
            const cls = ['fb-row', isSel && 'selected', i === cursorIndex && 'cursor', rowOver === e.name && 'fb-drop-target', e.name.startsWith('.') && 'hidden-file']
              .filter(Boolean)
              .join(' ')
            return (
              <tr
                key={e.name}
                id={rowId(i)}
                className={cls}
                data-name={e.name}
                data-type={e.type}
                data-index={i}
                data-path={path}
                aria-selected={isSel}
                draggable
                onClick={(ev) => onRowClick(e.name, ev)}
                onDoubleClick={() => onOpen(e.name)}
                onContextMenu={(ev) => onContextMenu(ev, e.name)}
                onDragStart={(ev) => onRowDragStart(e.name, ev)}
                onDragOver={(ev) => {
                  if (!folder || !canDrop(ev) || (isSel && !isUpload(ev))) return
                  ev.preventDefault()
                  ev.stopPropagation()
                  ev.dataTransfer.dropEffect = isUpload(ev) ? 'copy' : 'move'
                  setRowOver(e.name)
                }}
                onDragLeave={() => setRowOver((r) => (r === e.name ? null : r))}
                onDrop={(ev) => {
                  if (!folder) return
                  ev.preventDefault()
                  ev.stopPropagation()
                  setRowOver(null)
                  setZoneOver(false)
                  onDrop(path, ev)
                }}
              >
                <td className="fb-col-name">
                  <span className="fb-name">
                    <EntryIcon entry={e} />
                    <span className="fb-name-text" title={e.name}>
                      {e.name}
                    </span>
                    {e.type === 'link' && (
                      <span className="fb-link-target muted" title={e.link_target}>
                        → {e.link_target}
                        {!e.link_type && ' (broken)'}
                      </span>
                    )}
                  </span>
                </td>
                <td className="fb-col-size">
                  {folder ? (
                    <FolderSizeCell name={e.name} size={size} onSize={() => onFolderSize(path)} />
                  ) : e.type === 'file' || e.link_type === 'file' ? (
                    fileSize(e.size)
                  ) : (
                    <span className="muted">—</span>
                  )}
                </td>
                <td className="fb-col-time" title={fullTime(e.mtime)}>
                  {shortTime(e.mtime)}
                </td>
                <td className="fb-col-perm">
                  <span className="mono fb-perm">{permString(e.mode)}</span> <span className="muted">{owner(e)}</span>
                </td>
              </tr>
            )
          })}
          {entries.length === 0 && (
            <tr className="fb-empty-row">
              <td colSpan={4} className="muted">
                {loading ? 'Loading…' : emptyText}
              </td>
            </tr>
          )}
        </tbody>
      </table>
      {zoneOver && (
        <div className="fb-drop-note" aria-hidden="true">
          Drop to upload to <span className="mono">{dir}</span>
        </div>
      )}
    </div>
  )
}

function FolderSizeCell({ name, size, onSize }: { name: string; size: FolderSize | undefined; onSize: () => void }) {
  if (size === 'busy') return <span className="muted">…</span>
  if (size && size !== 'failed') {
    return (
      <span title={size.partial ? 'Some subfolders could not be read.' : undefined}>
        {size.partial ? '≥ ' : ''}
        {fileSize(size.bytes)}
      </span>
    )
  }
  return (
    <button
      type="button"
      className="btn ghost small fb-du"
      tabIndex={-1}
      aria-label={`Folder size of ${name}`}
      title={size === 'failed' ? 'Failed. Try again.' : 'Folder size'}
      onClick={(ev) => {
        ev.stopPropagation()
        onSize()
      }}
      onDoubleClick={(ev) => ev.stopPropagation()}
    >
      <SizeIcon />
    </button>
  )
}
