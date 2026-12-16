import type { ReactNode } from 'react'
import { useApp } from '../app-context'
import { openExternal } from '../lib/openExternal'
import { readShell } from '../lib/shell'

/**
 * A small Markdown subset for release notes: headings, lists, paragraphs, code blocks,
 * **bold**, `code` and [links](https://…). It builds React elements, so raw HTML in the
 * input stays text.
 */
export function Markdown({ source, className }: { source: string; className?: string }) {
  return <div className={className ? `md ${className}` : 'md'}>{blocks(source)}</div>
}

type Block =
  | { kind: 'h'; level: number; text: string }
  | { kind: 'p'; text: string }
  | { kind: 'ul' | 'ol'; items: string[] }
  | { kind: 'code'; text: string }

const HEADING = /^(#{1,6})\s+(.*?)\s*#*\s*$/
const BULLET = /^\s*[-*+]\s+(.*)$/
const NUMBERED = /^\s*\d+[.)]\s+(.*)$/
const FENCE = /^\s*(```|~~~)/

function parseBlocks(source: string): Block[] {
  const out: Block[] = []
  const lines = source.replace(/\r\n?/g, '\n').split('\n')
  let para: string[] = []
  const flush = () => {
    if (para.length) out.push({ kind: 'p', text: para.join(' ') })
    para = []
  }
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i]
    if (FENCE.test(line)) {
      flush()
      const body: string[] = []
      for (i++; i < lines.length && !FENCE.test(lines[i]); i++) body.push(lines[i])
      out.push({ kind: 'code', text: body.join('\n') })
      continue
    }
    if (!line.trim()) {
      flush()
      continue
    }
    const h = HEADING.exec(line)
    if (h) {
      flush()
      out.push({ kind: 'h', level: h[1].length, text: h[2] })
      continue
    }
    const b = BULLET.exec(line)
    const n = b ? null : NUMBERED.exec(line)
    if (b || n) {
      flush()
      const kind = b ? 'ul' : 'ol'
      const last = out[out.length - 1]
      const text = (b ?? n)![1]
      if (last && last.kind === kind) last.items.push(text)
      else out.push({ kind, items: [text] })
      continue
    }
    // A continuation line of a list item, or a paragraph line.
    const last = out[out.length - 1]
    if (!para.length && last && (last.kind === 'ul' || last.kind === 'ol') && /^\s+/.test(line)) {
      last.items[last.items.length - 1] += ` ${line.trim()}`
      continue
    }
    para.push(line.trim())
  }
  flush()
  return out
}

function blocks(source: string): ReactNode[] {
  return parseBlocks(source).map((b, i) => {
    switch (b.kind) {
      case 'h': {
        // Headings stay small inside a card.
        const Tag = b.level <= 1 ? 'h3' : b.level === 2 ? 'h4' : 'h5'
        return (
          <Tag key={i} className="md-h">
            <Inline text={b.text} />
          </Tag>
        )
      }
      case 'p':
        return (
          <p key={i}>
            <Inline text={b.text} />
          </p>
        )
      case 'code':
        return (
          <pre key={i} className="mono">
            <code>{b.text}</code>
          </pre>
        )
      default: {
        const List = b.kind
        return (
          <List key={i}>
            {b.items.map((t, j) => (
              <li key={j}>
                <Inline text={t} />
              </li>
            ))}
          </List>
        )
      }
    }
  })
}

// `code`, **bold** / __bold__, [text](url).
const INLINE = /`([^`]+)`|\*\*(.+?)\*\*|__(.+?)__|\[([^\]]+)\]\(([^)\s]+)\)/g

function Inline({ text }: { text: string }) {
  const parts: ReactNode[] = []
  let at = 0
  for (const m of text.matchAll(INLINE)) {
    const start = m.index ?? 0
    if (start > at) parts.push(text.slice(at, start))
    const key = parts.length
    if (m[1] !== undefined) parts.push(<code key={key}>{m[1]}</code>)
    else if (m[2] !== undefined || m[3] !== undefined)
      parts.push(
        <strong key={key}>
          <Inline text={m[2] ?? m[3]} />
        </strong>,
      )
    else parts.push(<MdLink key={key} label={m[4]} url={m[5]} />)
    at = start + m[0].length
  }
  if (at < text.length) parts.push(text.slice(at))
  return <>{parts}</>
}

/** Only http(s) links become links; anything else stays text. */
function MdLink({ label, url }: { label: string; url: string }) {
  const { client } = useApp()
  if (!/^https?:\/\//i.test(url)) return <>{label}</>
  return (
    <a
      href={url}
      target="_blank"
      rel="noreferrer"
      onClick={(ev) => {
        if (readShell() === null) return
        ev.preventDefault()
        void openExternal(client, url).catch(() => window.open(url, '_blank', 'noopener'))
      }}
    >
      <Inline text={label} />
    </a>
  )
}
