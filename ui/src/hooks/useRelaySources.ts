import { useApp } from '../app-context'
import { relaySources } from '../lib/relays'
import { usePoll } from './usePoll'

/** The relays of the profiles (local hub) or this relay (relay context). */
export function useRelaySources() {
  const { client, relay } = useApp()
  const local = relay === null
  // A relay has no profiles: it shows itself.
  const profiles = usePoll((signal) => (local ? client.profiles(signal) : Promise.resolve([])), local ? 30_000 : 0, `relays-profiles:${local}`)
  return { local, profiles, list: relaySources(profiles.data, relay, client) }
}
