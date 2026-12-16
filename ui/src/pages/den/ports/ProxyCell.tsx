import { CopyButton } from '../../../components/CopyButton'
import { CopyIcon } from './icons'
import { KeepPathCheck } from './RouteOptionsEditor'

export type Via = 'local' | 'relay'

export const PROXY_HINT = 'HTTP and WebSocket only. Raw TCP needs an entrance.'

/** The help of the Relay button when the relay link is a quick route on the routes host. */
export const RELAY_ROUTE_HINT = 'A secret link on an address of its own. It stops after a day without use. A new click makes a new link.'

const VIA_LABEL: Record<Via, string> = { local: 'This machine', relay: 'Relay' }

interface Props {
  port: number
  urls?: Partial<Record<Via, string>>
  /** Mint through the local hub. */
  local: boolean
  /** Mint through the relay. */
  relay: boolean
  /** The relay link is a quick route on the routes host: the Relay button shows Keep the path. */
  relayRoute: boolean
  keepPath: boolean
  onKeepPath: (keep: boolean) => void
  busy: boolean
  onMint: (via: Via) => void
  onOpen: (url: string) => void
}

/** Quick links of a port: one button per way to make a proxy URL; a made URL shows with Copy and Open. */
export function ProxyCell({ port, urls, local, relay, relayRoute, keepPath, onKeepPath, busy, onMint, onOpen }: Props) {
  const ways = (['local', 'relay'] as const).filter((v) => (v === 'local' ? local : relay))
  if (ways.length === 0) return null
  return (
    <span className="port-urls">
      <span className="muted small">Proxy URL</span>
      {ways.map((via) => {
        const url = urls?.[via]
        if (!url) {
          const route = via === 'relay' && relayRoute
          return (
            <span key={via} className="port-mint-group">
              <button
                type="button"
                className="btn small port-mint"
                aria-label={`Proxy URL of port ${port} via ${via === 'local' ? 'this machine' : 'the relay'}`}
                title={route ? RELAY_ROUTE_HINT : PROXY_HINT}
                disabled={busy}
                onClick={() => onMint(via)}
              >
                {VIA_LABEL[via]}
              </button>
              {route && <KeepPathCheck compact keep={keepPath} onChange={onKeepPath} prefix="/f/<team>/<name>/" />}
            </span>
          )
        }
        return (
          <span key={via} className="port-url-cell">
            <span className="muted small port-via">{VIA_LABEL[via]}</span>
            <code className="port-url" title={url}>
              {url}
            </code>
            <CopyButton text={url} label={`Copy URL of port ${port} via ${VIA_LABEL[via]}`} className="btn small ghost" icon={<CopyIcon />} />
            <button type="button" className="btn small" aria-label={`Open port ${port} via ${VIA_LABEL[via]}`} onClick={() => onOpen(url)}>
              Open <span aria-hidden="true">↗</span>
            </button>
          </span>
        )
      })}
    </span>
  )
}
