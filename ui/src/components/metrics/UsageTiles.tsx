import type { DenUsage, MetricNote } from '../../api/types'
import { denTiles, notesFor, type TileData } from '../../lib/metrics'
import { InfoGlyph } from '../engine/icons'
import { Tip } from '../Tip'

/**
 * Tiles with the notes of their metric. A tile shows its label, value, meter and one short
 * token; the exact numbers are in its tooltip, a note is an "i" beside the label with the
 * note as its tooltip. A missing note replaces the value with "—".
 */
export function TileGrid({ tiles, notes, label }: { tiles: TileData[]; notes?: MetricNote[] | null; label: string }) {
  return (
    <ul className="usage-tiles" aria-label={label}>
      {tiles.map((t) => {
        const own = notesFor(notes, t.metric)
        const missing = own.some((n) => n.missing)
        return (
          <li key={t.label} className="usage-tile" aria-label={t.label}>
            <Tip text={missing ? '' : (t.detail ?? '')} className="usage-tile-tip">
              <span className="usage-tile-head">
                <span className="usage-tile-label">{t.label}</span>
                {own.length > 0 && (
                  <Tip text={own.map((n) => n.text).join('\n')} className="usage-tile-note">
                    <InfoGlyph size={12} />
                    <span className="sr-only">Note</span>
                  </Tip>
                )}
              </span>
              <strong className="usage-tile-value">{missing ? '—' : t.value}</strong>
              <span className="usage-tile-foot">
                {!missing && t.share !== undefined && (
                  <span className={t.share >= 0.9 ? 'meter full' : 'meter'} aria-hidden="true">
                    <span style={{ width: `${Math.round(t.share * 100)}%` }} />
                  </span>
                )}
                {!missing && t.short && <span className="muted small">{t.short}</span>}
              </span>
            </Tip>
          </li>
        )
      })}
    </ul>
  )
}

/** The live tiles of one den: CPU, memory, disk, network, block IO and PIDs. */
export function UsageTiles({ usage }: { usage: DenUsage }) {
  return <TileGrid tiles={denTiles(usage)} notes={usage.notes} label="Live usage" />
}

/** Notes of the node about metrics without a tile here. */
export function NoteList({ notes }: { notes: MetricNote[] }) {
  if (notes.length === 0) return null
  return (
    <ul className="usage-notes small" aria-label="Notes">
      {notes.map((n) => (
        <li key={`${n.metric}\n${n.text}`}>{n.text}</li>
      ))}
    </ul>
  )
}
