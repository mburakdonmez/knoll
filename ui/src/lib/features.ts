/** First Knoll version of each node feature (internal/model/features.go). */
export const FEATURE_SINCE: Record<string, string> = {
  prepare: '0.2.2',
  jobs: '0.2.2',
  images: '0.2.2',
  upgrade: '0.2.3',
  ports: '0.2.3',
  fs: '0.2.3',
  record: '0.2.4',
  secrets: '0.2.4',
  /** The hub sends the release files to a node that cannot read the releases. */
  upgrade_files: '0.2.5',
  /** POST /api/v1/dens/{id}/secrets/use: a team secret into a running den. */
  secret_use: '0.2.12',
  /** /api/v1/metrics/...: current usage, history and processes. */
  metrics: '0.2.15',
  /** /api/v1/dens/{id}/activity...: the activity log of a den. */
  activity: '0.2.15',
  /** UDP ports: ?protocol=udp, /ports/{port}/udp, udp_ports and /listening?protocol=all. */
  udp: '0.2.21',
  /** /api/v1/entrances and /api/v1/dens/{id}/entrances: den entrances that listen in its dens. */
  entrances: '0.2.21',
  /** POST /api/v1/upgrade installs a Homebrew cask (the desktop app); older nodes refuse it. */
  upgrade_cask: '0.2.24',
  /** Engine.gvisor, default_isolation and the actions set_isolation, add_gvisor, update_gvisor and remove_gvisor. */
  engine_gvisor: '0.2.24',
  /** Den clone: dens/{id}/clone/source, POST dens/{id}/clone, /api/v1/clones... and Den.clone. */
  clone: '0.2.29',
  /** Den.delete_on_stop and deleted, CreateDenRequest.delete_on_stop, PATCH of a den and POST .../restart. */
  delete_on_stop: '0.2.29',
  /** Den archives: GET dens/{id}/export and POST /api/v1/imports. */
  den_archive: '0.3.0',
  /** DELETE of a den with ?forget=true, Den.engine_other and Engine.other_engines. An older node deletes the den. */
  den_forget: '0.3.2',
  /** GET dens/{id}/audio/speaker: the sound of a desktop den. */
  audio: '0.3.4',
  /** GET dens/{id}/audio/microphone: the microphone of a user in a desktop den. */
  microphone: '0.3.4',
}

/** First Knoll version of each relay feature. */
export const RELAY_FEATURE_SINCE: Record<string, string> = {
  upgrade: '0.2.3',
  secrets: '0.2.4',
  /** Admin user, team, node and settings changes, and GET admin/users/{id}. */
  manage: '0.2.4',
  /** Secret store admin: store choice, unlock and lock, rotate, backup and restore. */
  secrets_admin: '0.2.5',
  /** POST admin/teams: the operator makes a team for any user. */
  teams_admin: '0.2.5',
  /** /install.sh, /install.ps1, /releases, GET relay/install and POST admin/teams/{team}/pairings. */
  install: '0.2.5',
  /** The relay grants POST /api/v1/dens/{id}/secrets/use of a node. */
  secret_use: '0.2.12',
  /** GET /api/v1/metrics/current of the relay, and the metrics routes of the proxy. */
  metrics: '0.2.15',
  /** TOTP secrets: kind and totp, POST secrets/{name}/otp, the use value, and the clock check. */
  totp: '0.2.15',
  /** Relay routes: team entrances, /f/ on the routes host, route logins, admin/entrances and the expose actions. */
  routes: '0.2.21',
  /** Relay ports: entrance kind relay_port, the action expose.port and admin/entrances relay_ports. */
  relay_ports: '0.2.21',
  /** knoll connect: entrance kind connect, the action connect and GET entrances/{name}/connect. */
  connect: '0.2.21',
  /** The relay grants den entrances of its nodes and carries the cross-node ones. */
  entrance_dial: '0.2.21',
  /** Limits of public and link entrances: admin/entrances limits and admin/teams entrance_limits. */
  entrance_limits: '0.2.21',
  /**
   * admin/upgrade/files and from_hub on admin/upgrade: the relay host upgrades with the release files of a hub,
   * like a node. The name is older than this meaning (0.2.25 to 0.2.27 also took a GitHub token from the operator).
   */
  update_token: '0.2.25',
  /** The relay grants POST dens/{id}/clone of a node and carries clones between nodes. */
  clone: '0.2.29',
  /** POST relay/identity: a node moves its link to a new URL of the relay. */
  relay_identity: '0.3.2',
  /** View on a den is enough for its audio/speaker. An older relay wants manage on the node. */
  audio: '0.3.4',
  /** Use on a den is enough for its audio/microphone. An older relay wants manage on the node. */
  microphone: '0.3.4',
}

/** First Knoll version of each local hub feature (api_features of GET /api/v1/me). */
export const HUB_FEATURE_SINCE: Record<string, string> = {
  /** /api/v1/entrances: one list of every forward entrance. */
  entrances: '0.2.21',
  /** /api/v1/local/forwards: local ports that the hub forwards to den ports. */
  forwards: '0.2.7',
  /** GET /api/v1/metrics/current: the usage of every node. */
  metrics: '0.2.15',
  /** ForwardRequest.protocol and EntranceRequest.protocol udp. */
  udp: '0.2.21',
  /** /api/v1/updates/all...: upgrade every node, relay host and this machine. */
  upgrade_all: '0.2.31',
  /** PATCH /api/v1/links/{id}: change the relay URL of a link. */
  link_url: '0.3.2',
  /** /api/v1/lost-links: the dens whose link is not in config.json. */
  lost_links: '0.3.2',
}

/** The newest version that did not report api_features; a development build without the list gets its features. */
const LAST_UNREPORTED = '0.2.2'

type Core = [number, number, number]

/** The x.y.z core of "v1.2.3", "1.2.3-rc.1" or "v0.2.2-3-gabc"; null for "dev". */
export function versionCore(v: string | undefined): Core | null {
  const m = /^v?(\d+)\.(\d+)\.(\d+)(?:[-+].*)?$/.exec((v ?? '').trim())
  return m ? [Number(m[1]), Number(m[2]), Number(m[3])] : null
}

/** -1, 0 or 1 by the x.y.z core; versions that cannot be read compare as equal. */
export function compareVersions(a: string | undefined, b: string | undefined): number {
  const x = versionCore(a)
  const y = versionCore(b)
  if (!x || !y) return 0
  for (let i = 0; i < 3; i++) if (x[i] !== y[i]) return x[i] < y[i] ? -1 : 1
  return 0
}

/** The reported features, or the features of the version for nodes and relays older than the list. */
export function inferFeatures(
  version: string | undefined,
  reported: readonly string[] | null | undefined,
  since: Record<string, string> = FEATURE_SINCE,
): string[] {
  if (reported) return [...reported]
  const v = versionCore(version) ? version : LAST_UNREPORTED
  return Object.keys(since)
    .filter((f) => compareVersions(v, since[f]) >= 0)
    .sort()
}

interface Versioned {
  version?: string
  api_features?: string[] | null
}

/** The node has the feature. A node without version information (offline) is not checked. */
export function hasFeature(node: Versioned | undefined, feature: string): boolean {
  if (!node || (node.version === undefined && node.api_features == null)) return true
  return inferFeatures(node.version, node.api_features).includes(feature)
}

/** The relay has the feature. False until the relay info loads. */
export function relayHasFeature(info: Versioned | null | undefined, feature: string): boolean {
  if (!info) return false
  return inferFeatures(info.version, info.api_features, RELAY_FEATURE_SINCE).includes(feature)
}

/** The UI talks to a local hub (context "local") that has the feature. A relay has no hub features. */
export function hubHasFeature(me: (Versioned & { context: 'local' | 'relay' }) | null | undefined, feature: string): boolean {
  if (me?.context !== 'local') return false
  return inferFeatures(me.version, me.api_features, HUB_FEATURE_SINCE).includes(feature)
}
