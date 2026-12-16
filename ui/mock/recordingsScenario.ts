import { NODE_FEATURES, type MockNode } from './nodes.ts'
import { stamp, type MockRecordings } from './recordings.ts'

/**
 * ?mock=recordings: the recordings of agent-browser on linux-box (team Acme). One node recording
 * runs, older ones are done, two are on this machine, and the node allows one more folder.
 */
export function seedRecordings(nodes: Map<string, MockNode>, local: MockRecordings, profile: string) {
  const wsl = nodes.get('n-wsl')!
  wsl.info.api_features = NODE_FEATURES
  const den = [...wsl.dens.values()].find((b) => b.name === 'agent-browser')!
  den.state = 'running'
  const node = wsl.recordings
  node.reset()
  local.reset()
  node.setFolders(['/srv/videos'])
  node.mkdir('/srv/videos/demos')
  const named = (dir: string, min: number) => `${dir}/agent-browser-${stamp(new Date(Date.now() - min * 60_000))}.mp4`
  const nodeDir = `${node.root}/agent-browser`

  node.add({ den, where: 'node', path: `${nodeDir}/login-flow.mp4`, startedMin: 125, durationSec: 186, bytes: 4_600_000, stop: 'user' })
  node.add({ den, where: 'node', path: '/srv/videos/demos/checkout-demo.mp4', startedMin: 34, durationSec: 65, bytes: 1_600_000, stop: 'max_duration' })
  node.add({ den, where: 'node', path: named(nodeDir, 31), startedMin: 31, durationSec: 42, bytes: 1_100_000, stop: 'user' })
  node.add({ den, where: 'node', path: named(nodeDir, 0.2), startedMin: 0.2, durationSec: 0, bytes: 0 })

  const nodeRef = `${profile}:t-acme:n-wsl`
  local.add({ den, where: 'local', nodeRef, path: named(local.root, 7), startedMin: 7, durationSec: 102, bytes: 2_400_000, stop: 'den_stopped' })
  local.add({ den, where: 'local', nodeRef, path: named(local.root, 4), startedMin: 4, durationSec: 95, bytes: 2_200_000, stop: 'user' })
}
