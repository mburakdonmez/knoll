import { listRecordings } from '../api/recording'
import type { Den, Recording } from '../api/types'
import { useApp } from '../app-context'
import { useBrowserRecordings } from '../lib/browserRecordings'
import { useJobs } from '../lib/jobs'
import { runningFor } from '../lib/recording'
import { usePoll } from './usePoll'

/**
 * The recordings of a den that run now: on the node (while Den.recording
 * is true, polled every 2 s), on this machine (the local hub list of the jobs
 * provider) and in this browser tab. `nodeCalls`: the node has the record
 * feature and the caller has "use".
 */
export function useDenRecordings(nodeRef: string, den: Den | undefined, nodeCalls: boolean) {
  const { client } = useApp()
  const jobs = useJobs()
  const browser = useBrowserRecordings()
  const id = den?.id ?? ''
  const watch = nodeCalls && !!den?.recording
  const node = usePoll(
    (signal) => (watch ? listRecordings(client, nodeRef, id, signal) : Promise.resolve([] as Recording[])),
    watch ? 2000 : 0,
    `den-recordings:${nodeRef}:${id}:${watch}`,
  )
  const running: Recording[] = [
    ...(node.data ?? []).filter((r) => r.state === 'running'),
    ...runningFor(jobs?.local ?? undefined, nodeRef, id),
    ...runningFor(browser, nodeRef, id),
  ]
  return { running, reload: node.reload }
}
