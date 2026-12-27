// Hand-written mirror of internal/model/model.go and internal/model/teams.go.
// Keep both in sync. Go time.Time values are RFC 3339 strings.

import type { EntranceLimits, RelayEntrances } from './entrances.ts'
import type { Port } from './ports.ts'

export type DenKind = 'desktop' | 'shell'
export type DenState = 'creating' | 'running' | 'stopped' | 'error'
export type Runtime = 'auto' | 'runc' | 'runsc'

export const RUNTIMES: readonly Runtime[] = ['auto', 'runc', 'runsc']

/** In a create request, an absent field takes the kind default. In a den, absent means no limit. */
export interface Resources {
  cpus?: number
  memory_mb?: number
}

/** Create defaults per kind, capped at the node capacity. */
export interface DefaultResources {
  desktop: Resources
  shell: Resources
}

export interface Display {
  width: number
  height: number
}

export interface Den {
  id: string
  name: string
  node_id: string
  kind: DenKind
  /** Engine id the den runs on ("docker", "builtin"). The UI calls it the runtime. */
  engine: string
  /** OCI runtime of the container: runc or runsc. */
  isolation: string
  image: string
  state: DenState
  error?: string
  resources: Resources
  display?: Display
  vnc_password?: string
  created_at: string
  /** Last use: create, start, exec, files, display input, VNC, terminal. Coarse (10 s). */
  last_active_at?: string
  labels?: Record<string, string>
  /** Pull of a custom image while the den is creating. */
  progress?: Progress
  /** Filled by a relay. */
  tags?: string[]
  created_by?: User
  /** The caller's actions on this den. Absent: no relay checks (local hub). */
  allowed?: string[]
  /** Enabled forwarded ports, ascending. */
  ports?: number[]
  /** Enabled UDP ports, ascending (node feature udp). */
  udp_ports?: number[]
  /** True while a recording written on the node runs. */
  recording?: boolean
  /** Why the running den needs a restart, for example new runsc arguments. Absent: no restart. */
  restart_needed?: string
  /** Attached team secrets: names and targets, never values. */
  secrets?: SecretRef[]
  /** Id of the user who attached the secrets. */
  secrets_by?: string
  /** Activity log mode (node feature activity). */
  activity?: ActivityMode
  /** Set while the den takes part in a clone job (node feature clone). */
  clone?: DenClone
  /** The node deletes the den when it stops; a restart keeps it (node feature delete_on_stop). */
  delete_on_stop?: boolean
  /** Only in the answer of a stop that deleted the den (delete_on_stop). */
  deleted?: boolean
  /** The container is in another engine than the one in use: calls answer 409 engine_other (node feature den_forget). */
  engine_other?: boolean
}

/** Body of PATCH of a den (node feature delete_on_stop). An absent field keeps its value. */
export interface UpdateDenRequest {
  /** On needs a running den. */
  delete_on_stop?: boolean
}

export interface CreateDenRequest {
  name?: string
  kind: DenKind
  /** Engine to run on; absent takes the default engine of the node. */
  engine?: string
  /** runc, runsc or auto. */
  isolation?: string
  image?: string
  resources?: Resources
  display?: Display
  env?: Record<string, string>
  labels?: Record<string, string>
  /** Team secrets to attach. Only through a relay. */
  secrets?: SecretRef[]
  /** Activity log of the new den; absent takes the node defaults. */
  activity?: ActivitySettings
  /** Delete the den when it stops (node feature delete_on_stop). */
  delete_on_stop?: boolean
}

export interface ExecRequest {
  cmd?: string[]
  shell?: string
  stdin?: string
  workdir?: string
  env?: Record<string, string>
  user?: string
  timeout_sec?: number
}

export interface ExecResult {
  exit_code: number
  stdout: string
  stderr: string
  timed_out?: boolean
  duration_ms: number
}

export type InputAction = 'click' | 'double_click' | 'move' | 'drag' | 'type' | 'key' | 'scroll'

export interface InputRequest {
  action: InputAction
  x?: number
  y?: number
  to_x?: number
  to_y?: number
  button?: 'left' | 'right' | 'middle'
  text?: string
  keys?: string
  dx?: number
  dy?: number
  /** Wait between keys of type and key. Default immediate. Node feature "typing". */
  typing?: TypingOptions
  /** How the pointer moves to the target of move, click, double_click and drag. Default instant. Node feature "motion". */
  motion?: MotionOptions
}

export type TypingMode = 'immediate' | 'fixed' | 'human'

/** Zero or missing fields get the defaults of the mode. */
export interface TypingOptions {
  /** human needs the node feature "human_input". */
  mode?: TypingMode
  /** fixed: wait after each key, 1 to 2000 ms, default 60. */
  delay_ms?: number
  /** human: shortest wait, 1 to 2000 ms, default 40. */
  min_ms?: number
  /** human: longest wait, 1 to 2000 ms, default 160. */
  max_ms?: number
  /** human, type only: longest extra pause after a blank or punctuation, 0 to 5000 ms, default 250. */
  pause_ms?: number
}

export type MotionMode = 'instant' | 'linear' | 'linear-ease' | 'human'

/** Missing fields get the defaults of the mode. The human fields are errors in the other modes. */
export interface MotionOptions {
  /** human needs the node feature "human_input". */
  mode?: MotionMode
  /** Time of the move, 20 to 10000 ms. Default: linear 300, linear-ease 400, human 600 (the mean of a 400 px move). */
  duration_ms?: number
  /** Pointer positions a second, 10 to 1000, default 120. */
  steps_per_sec?: number
  /** human: bend of the path, 0 to 1, default 0.3. */
  curvature?: number
  /** human: hand tremor in pixels, 0 to 10, default 1.5. */
  jitter_px?: number
  /** human: how much the time changes between moves, 0 to 1, default 0.3. */
  speed_variance?: number
  /** human: 1 never overshoots, default 0.8. */
  precision?: number
}

/** Response of POST /dens/{id}/input. Nodes before 0.2.4 answer 204 (undefined). */
export interface InputResult {
  keys?: number
  /** Typing mode of type and key, motion mode of a move. */
  mode?: TypingMode | MotionMode
  duration_ms: number
  /** Motion: pointer positions sent, the rate used, and the pointer position at the end (always the target). */
  steps?: number
  steps_per_sec?: number
  final?: { x: number; y: number }
}

export interface DenCounts {
  running: number
  total: number
}

/** One engine ("runtime" in the UI) in NodeInfo and NodeSummary. */
export interface NodeEngine {
  id: string
  name: string
  default: boolean
  /** Answers: dens can be created on it. The fields below are set only when ready. */
  ready: boolean
  /** Version text, for example "docker 29.3.1 (Docker Desktop)". */
  engine?: string
  os?: string
  arch?: string
  isolations: string[] | null
  /** Isolation of a create that names none. */
  default_isolation?: string
  kinds: DenKind[] | null
  hints?: string[]
  /** Of this engine (macOS built-in: its VM). */
  capacity?: Capacity
  default_resources?: DefaultResources
  dens: DenCounts
}

/** State of one knoll image of the default engine. */
export interface NodeImage {
  kind: DenKind
  status: ImageState
}

export interface NodeInfo {
  id: string
  name: string
  os: string
  arch: string
  version: string
  backend: string
  dens: DenCounts
  max_dens?: number
  /** Engine of new dens when the request names none; "" when none. */
  default_engine: string
  /** Every engine option of the node, the default first. */
  engines: NodeEngine[] | null
  /** The default engine is ready and all its knoll images are ready or outdated. */
  ready: boolean
  /** Knoll images of the default engine; empty when it is not ready. */
  images: NodeImage[] | null
  /** The image_update_mode and image_source settings of the node. */
  image_update_mode?: UpdateMode
  image_source?: ImageSource
  /** Node API features (see lib/features). Absent from nodes older than 0.2.3. */
  api_features?: string[] | null
  /** Update state of the node's Knoll; absent without an updater. */
  update?: UpdateStatus
}

export interface NodeSummary {
  id: string
  /** Path segment for /api/v1/nodes/{ref}/...; equals id except on a local hub with profiles. */
  ref: string
  /** Local hub: the profile this node came from. */
  profile?: string
  team_id?: string
  team_name?: string
  tags?: string[]
  /** The caller's actions on the node. Absent: no relay checks (local node). */
  allowed?: string[]
  name: string
  os: string
  arch: string
  online: boolean
  local: boolean
  via: 'local' | 'relay' | 'self'
  /** Local hub: the id of the link that proves via "self". */
  link?: string
  last_seen?: string
  dens: DenCounts
  default_engine: string
  engines: NodeEngine[] | null
  ready: boolean
  images: NodeImage[] | null
  /** The image_update_mode of the node; absent from older nodes ("ask"). */
  image_update_mode?: UpdateMode
  /** Knoll version, features and update state of the node; relay: only while online. */
  version?: string
  api_features?: string[] | null
  update?: UpdateStatus
}

/** GET /api/v1/dens: the dens of every node, and one error per node that did not answer. */
export interface DenList {
  dens: DenEntry[]
  errors: DenListError[]
}

/** A den with the node it runs on. node_ref routes /api/v1/nodes/{ref}/... */
export interface DenEntry {
  den: Den
  node_ref: string
  node_id: string
  node_name: string
  profile?: string
  team_id?: string
  team_name?: string
  relay_url?: string
  via: NodeSummary['via']
}

export interface DenListError {
  node_ref: string
  node_name: string
  error: string
  /** Set when the nodes of this profile, or of one team of it, are not known. node_ref is then no node. */
  profile?: string
  /** The node answered, but a den of it is not valid and not in the list. */
  listed?: boolean
}

// Teams, users and permissions

export type Role = 'owner' | 'manager' | 'member' | 'viewer'
export const ROLES: readonly Role[] = ['owner', 'manager', 'member', 'viewer']

export type Action =
  | 'view'
  | 'use'
  | 'forward'
  | 'expose.team'
  | 'expose.link'
  | 'expose.public'
  | 'expose.port'
  | 'connect'
  | 'create'
  | 'delete'
  | 'manage'
  | 'upgrade'
  | 'list'
  | 'read'
  | 'write'
export const NODE_ACTIONS: readonly Action[] = ['view', 'create', 'manage', 'upgrade']
export const DEN_ACTIONS: readonly Action[] = [
  'view',
  'use',
  'forward',
  'expose.team',
  'expose.link',
  'expose.public',
  'expose.port',
  'connect',
  'delete',
  'manage',
]
export const SECRET_ACTIONS: readonly Action[] = ['list', 'use', 'read', 'write', 'delete', 'manage']

export interface User {
  id: string
  email: string
  name?: string
  email_verified: boolean
  created_at?: string
}

export interface TeamPlan {
  /** "unlimited" (plans off), "free" or "paid". */
  name: string
  paid_seats: number
  effective_seats: number
  max_members: number
  max_nodes: number
  max_dens: number
  /** none, active, past_due, canceled */
  billing_status: string
}

export interface TeamUsage {
  members: number
  nodes: number
  dens: number
}

export interface TeamSettings {
  member_node_actions: string[]
  member_den_actions: string[]
  /** Absent from relays older than 0.2.4. Default: list and use. */
  member_secret_actions?: string[]
}

export interface Team {
  id: string
  slug: string
  name: string
  /** The caller's role. */
  role: Role
  plan: TeamPlan
  usage: TeamUsage
  settings: TeamSettings
  created_at?: string
}

export interface CreateTeamRequest {
  name: string
  slug?: string
}

export interface UpdateTeamRequest {
  name?: string
  settings?: TeamSettings
}

export interface Member {
  user: User
  role: Role
  groups: string[]
  joined_at: string
}

export interface UpdateMemberRequest {
  role: Role
}

export interface Group {
  id: string
  name: string
  members: string[]
}

export interface GroupRequest {
  name?: string
  members?: string[]
}

export interface Invite {
  id: string
  email: string
  role: Role
  link?: string
  emailed: boolean
  expires_at: string
  created_by: string
  accepted_at?: string
}

export interface InviteRequest {
  email: string
  role: Role
}

export interface InviteInfo {
  team_name: string
  email: string
  role: Role
  expires_at: string
  has_user: boolean
}

export type Effect = 'allow' | 'deny'

export interface Rule {
  id: string
  subject: string
  resource: string
  actions: string[]
  effect: Effect
  note?: string
  created_by: string
  created_at: string
}

export interface RuleRequest {
  subject: string
  resource: string
  actions: string[]
  effect: Effect
  note?: string
}

export interface TagsRequest {
  name?: string
  tags?: string[]
}

export interface APIToken {
  id: string
  name: string
  prefix: string
  team_id?: string
  /** Only in the response of the create call. */
  token?: string
  expires_at?: string
  last_used_at?: string
  created_at: string
}

export interface APITokenRequest {
  name: string
  team_id?: string
  expires_in_days?: number
}

export interface SessionInfo {
  id: string
  client: string
  current: boolean
  created_at: string
  last_used_at: string
  expires_at: string
}

export interface DeviceAuth {
  device_code: string
  user_code: string
  verification_uri: string
  verification_uri_complete: string
  expires_in: number
  interval: number
}

/** GET /api/v1/auth/device?code= on a relay: the pending login a signed-in user approves. */
export interface DeviceInfo {
  user_code: string
  client: string
  expires_at: string
}

export interface DeviceApproveRequest {
  user_code: string
  approve: boolean
}

export interface LoginToken {
  token: string
  expires_at: string
}

export interface PasswordChangeRequest {
  current: string
  new: string
}

export interface BillingInfo {
  enabled: boolean
  seat_price_usd: number
  interval: string
  plan: TeamPlan
  usage: TeamUsage
  /** The caller is the owner. */
  can_manage: boolean
}

export interface CheckoutRequest {
  seats: number
}

export interface URLResponse {
  url: string
}

export interface PlanCatalog {
  /** false: every team is unlimited. */
  enabled: boolean
  free_members: number
  free_nodes: number
  free_dens: number
  /** Seats that upgrade with the first purchase. */
  free_seats: number
  seat_members: number
  seat_nodes: number
  seat_dens: number
  seat_price_usd: number
  /** Checkout is available. */
  billing: boolean
}

// Profiles and links (local hub)

export interface Profile {
  name: string
  relay_url: string
  user: User
  team?: string
  current: boolean
  expires_at?: string
  valid: boolean
}

export type ProfileLoginMethod = 'password' | 'device' | 'token'

export interface ProfileLoginRequest {
  relay_url: string
  method: ProfileLoginMethod
  email?: string
  password?: string
  signup?: boolean
  /** Owner setup code: the first signup on a relay without owner needs it. */
  setup_code?: string
  token?: string
  name?: string
}

export interface ProfileLoginResponse {
  profile?: Profile
  device?: DeviceAuth
}

export interface ProfileLoginPollRequest {
  relay_url: string
  device_code: string
  name?: string
}

export interface NodeLink {
  id: string
  relay_url: string
  team_id: string
  team_name: string
  node_id: string
  profile?: string
  connected: boolean
  error?: string
  /** In NodeLinks: the caller may remove this link. */
  can_remove?: boolean
  created_at: string
}

/** The team of this machine on the relay in the process of the hub. It is not a link. */
export interface HostTeam {
  relay_url: string
  team_id: string
  team_name: string
  node_id: string
}

/** GET /api/v1/links?host=true. host is absent when the hub runs no relay or its node is in no team there. */
export interface LinkList {
  links: NodeLink[]
  host?: HostTeam
}

/** A link id that dens of this machine have and config.json does not have. */
export interface LostLink {
  id: string
  dens: number
  den_ids?: string[]
  /** The user removed the link with this many of its dens: Knoll deletes them when their engine is in use. */
  removed_dens?: number
}

export interface LinkRequest {
  profile?: string
  team?: string
  relay_url?: string
  code?: string
}

/** Node API GET /api/v1/links, cut to what the caller may see. */
export interface NodeLinks {
  /** full: every link (this machine, or the owner of the link); team: this team and a count; none: nothing. */
  scope: 'full' | 'team' | 'none'
  /** The link the request came through; empty on this machine. */
  current?: string
  links?: NodeLink[]
  other_teams: number
}

// Hub

export interface Me {
  context: 'local' | 'relay'
  user?: User
  team?: Team
  teams?: Team[]
  version: string
  /** Local hub: its API features (see HUB_FEATURE_SINCE in lib/features). Absent on a relay. */
  api_features?: string[] | null
  /** Local hub: a random id of the hub process, new after each restart. */
  instance?: string
  /** Relay: the user is the operator of this relay. */
  operator?: boolean
  /** Relay: the user has no password yet (created by the operator, or after a reset). */
  no_password?: boolean
}

export interface Settings {
  node_name: string
  relay_host?: boolean
  relay_listen?: string
  /** Options of the relay in this process; "" clears one. A server of Knoll 0.3.2 and older does not send them. */
  public_url?: string
  routes_url?: string
  trusted_proxy?: string
  /** Read only: the owner setup code of the relay of this process while it has no owner. */
  relay_setup_code?: string
  /** Read only here: use /api/v1/links. */
  links?: NodeLink[] | null
  runner_enabled?: boolean
  default_runtime: string
  onboarded?: boolean
  notch_view?: boolean
  /** Dens the notch view lists: 1 to 10. Default 5. */
  notch_max_items?: number
  /** Live thumbnails of desktop dens in the notch view. Default true. */
  notch_previews?: boolean
  install_cli?: boolean
  /** GET always returns it; default "ask". */
  update_mode?: UpdateMode
  /** Default "stable". */
  update_channel?: UpdateChannel
  /** Write only: a GitHub token that reads the releases. "x" sets it, "" removes it, omitted keeps it. GET never returns it. */
  update_token?: string
  /** Read only. */
  update_token_set?: boolean
  /** After an app update: auto (queue the image update), ask (default: offer it) or off. */
  image_update_mode?: UpdateMode
  /** Default "release" (download). */
  image_source?: ImageSource
  /** Refresh the skills and MCP entries Knoll installed in AI agents after an update. Default true. */
  agents_auto_update?: boolean
  /** Update gVisor of the built-in runtime once after a Knoll update. Default true. */
  engine_auto_update?: boolean
  /** The desktop app starts in the background when the user logs in. Default false. */
  start_at_login?: boolean
  /** Read only: the server runs in the desktop app. */
  in_app?: boolean
}

export type UpdateMode = 'auto' | 'ask' | 'off'
export type UpdateChannel = 'stable' | 'beta'
export type UpdateState = 'idle' | 'checking' | 'available' | 'downloading' | 'ready' | 'installing' | 'error' | 'unsupported'
/** How this installation updates. */
export type UpdateMethod = 'self' | 'homebrew' | 'deb' | 'service' | 'system' | 'image' | 'none'

/** GET /api/v1/updates, and the answer of POST /api/v1/updates/check and /apply. Local hub only. */
/** The root helper of a machine (node feature root_helper). */
export interface RootHelperStatus {
  state: 'ready' | 'missing' | 'unsupported'
  version?: string
  /** How its setup gets root: without a question, or with one password prompt on that machine. */
  setup?: 'silent' | 'prompt'
  reason?: string
}

export interface UpdateStatus {
  current: string
  /** Newest version of the channel, after a check. */
  latest?: string
  channel: UpdateChannel
  mode: UpdateMode
  state: UpdateState
  /** While downloading, and while homebrew or deb installs ("Upgrading with Homebrew…", "Installing package…"). */
  progress?: Progress
  /** Release notes of latest, Markdown. */
  notes_md?: string
  published_at?: string
  /** Web page of latest: method "none" downloads it from there. */
  release_url?: string
  method: UpdateMethod
  /** Badge text of the method: "Self", "Homebrew", "Debian package", "Service" or "Manual". */
  method_label?: string
  /** The update needs root, and this machine has no root access without a password yet (Set up root access). */
  root_setup?: boolean
  /** The root helper of the machine: the root steps of updates run through it without a password. */
  root_helper?: RootHelperStatus
  /** homebrew, deb and service: what the user runs (homebrew and deb: the manual fallback). */
  command?: string
  /** One short line on the method, for example "Installed with Homebrew". */
  detail?: string
  last_check_at?: string
  error?: string
  /** A job made the update wait, until this time at most. From then on, the next try runs it, and the restart cancels the jobs. */
  waits_until?: string
  /** An update restarts no Knoll, so it cancels no job. The method does not tell it. Absent from Knoll 0.3.1 and older. */
  no_restart?: boolean
  /** The release source needs a GitHub token. */
  auth_required?: boolean
  /** The new version is installed and waits for a restart. "ready" without it: downloaded, not installed. */
  installed?: boolean
  /** Method system: the system services that run the same binary. The update restarts them too. */
  restarts?: string[]
  /** One of `restarts` runs a relay: a node upgrade also upgrades and restarts that relay. */
  restarts_relay?: boolean
  /** This process also runs the relay: only the relay operator upgrades it. Its node upgrade is the relay upgrade. */
  relay_host?: boolean
  /** GET /api/v1/admin/update of a relay host: the id of the node in the relay process. */
  node?: string
  /** An id of the machine, the same in every Knoll process on it (Linux; Knoll 0.2.23 and later). */
  machine?: string
  /** Relay host only: the systemd system service of the relay, for example knoll-relay.service. */
  unit?: string
  /** The running or the last install of an update by the updater process, with its steps and result. */
  run?: UpdateRun
}

export type UpdateRunState = 'running' | 'succeeded' | 'failed' | 'rolled_back'

/**
 * One install of an update by the updater process (`knoll update run`). Its id is the id of the
 * app_update job. Step ids: wait, backup, brew_update, download, install, verify, quarantine, start,
 * and after a failure restore and start_old.
 */
export interface UpdateRun {
  id: string
  from: string
  to: string
  state: UpdateRunState
  /** progress.step is the label of the active step, with its percent when known ("Download v0.2.91 42%"). */
  progress: Progress
  /** The last output lines (brew, dpkg). */
  log?: string[]
  /** One line, for example "Updated to v0.2.91" or "Update failed, back on v0.2.90: <reason>". */
  result?: string
  /** Why the run failed or rolled back, can be multi-line. */
  error?: string
  /** A command that repairs or finishes the update, for example "brew upgrade --cask <tap>/knoll". */
  command?: string
  /** homebrew, after a rollback: the version that Homebrew lists as installed. Absent when unknown. */
  pkg_version?: string
  started_at: string
  finished_at?: string
}

/** GET /api/v1/updates/releases (local hub): the newest version of each channel, read with the hub's own token. */
export interface LatestReleases {
  stable?: string
  beta?: string
  checked_at?: string
  error?: string
}

/** GET /api/v1/desktop/cli on the local listener inside the desktop app. */
export interface DesktopCLIStatus {
  enabled: boolean
  state: 'installed' | 'removed' | 'conflict' | 'unsupported' | 'error' | 'pending'
  path: string
  target: string
  path_note?: string
  message: string
}

/** GET /api/v1/desktop/start-at-login on the local listener inside the desktop app. */
export interface DesktopLoginStatus {
  enabled: boolean
  /** approval: macOS waits for the user in Login Items. user_off: turned off in Task Manager or the desktop's startup apps. */
  state: 'on' | 'off' | 'approval' | 'user_off' | 'conflict' | 'unsupported' | 'error' | 'pending'
  entry?: string
  command?: string
  message: string
  /** The app can open System Settings → General → Login Items. */
  open_settings?: boolean
}

export type EngineStatus =
  | 'unsupported'
  | 'not_found'
  | 'not_installed'
  | 'installing'
  | 'stopped'
  | 'starting'
  | 'running'
  | 'stopping'
  | 'error'

export type EngineAction =
  | 'set_default'
  | 'install'
  | 'start'
  | 'stop'
  | 'remove'
  | 'refresh'
  | 'cancel'
  | 'set_isolation'
  | 'add_gvisor'
  | 'update_gvisor'
  | 'remove_gvisor'
  /** builtin: saves auto_update as the setting engine_auto_update. */
  | 'set_auto_update'

/** A component of the built-in engine: its installed and pinned versions. */
export interface EngineVersion {
  component: 'gvisor' | 'docker' | 'lima'
  /** "gVisor", "Docker Engine", "Lima" */
  name: string
  /** Absent when Knoll does not know it. */
  installed?: string
  /** The version that this Knoll installs. */
  pinned: string
  outdated?: boolean
  /** The engine action that updates it (update_gvisor); absent: reported only. */
  action?: EngineAction
}

/** One gVisor update of the built-in engine. */
export interface EngineUpdateRun {
  from?: string
  to: string
  at: string
  /** After a Knoll update, not a click. */
  auto?: boolean
  /** Knoll version that ran it. */
  version: string
  /** Why it failed; the old runsc runs again. */
  error?: string
}

/** The automatic gVisor update of the built-in engine. */
export interface EngineAutoUpdate {
  /** Setting engine_auto_update (default on). */
  on: boolean
  last?: EngineUpdateRun
}

/** The kind of Docker engine that Knoll can add gVisor to. */
export type GVisorSetup = 'orbstack' | 'docker_desktop' | 'linux' | 'colima' | 'lima' | 'rancher_desktop'

/** gVisor of a Docker engine (node feature engine_gvisor). */
export interface EngineGVisor {
  setup: GVisorSetup
  /** "OrbStack", "Docker Engine" */
  name: string
  /** The daemon config that the actions change. */
  config: string
  /** The engine has runsc already. Without version, Knoll did not add it and does not change it. */
  present?: boolean
  /** The gVisor release that Knoll added. */
  version?: string
  /** The gVisor release of this Knoll. */
  latest: string
  /** Running containers: the Docker restart of an action restarts them. */
  running: number
  /** Why the actions are not available. */
  problem?: string
}

export type StepState = 'pending' | 'active' | 'done' | 'failed'

/** One step of a long engine action. The server lists all steps when the action starts. */
export interface ProgressStep {
  id: string
  label: string
  state: StepState
  /** Share of the whole action in percent; all steps add up to 100. */
  weight: number
  bytes_done?: number
  bytes_total?: number
}

export interface Progress {
  /** Labels of the active steps. */
  step: string
  percent?: number
  steps?: ProgressStep[]
  /** Sums of all download steps. */
  bytes_done?: number
  bytes_total?: number
  bytes_per_sec?: number
  /** Seconds the downloads still need at the current speed. */
  eta_sec?: number
  /** Length so far of a recording job (bytes_done is its size). */
  elapsed_sec?: number
}

/** Size of the builtin engine's VM (macOS). */
export interface EngineResources {
  cpus?: number
  memory_mb?: number
  disk_gb?: number
}

/** What a machine or an engine offers. */
export interface Capacity {
  cpus: number
  memory_mb: number
  disk_free_mb: number
}

export type RequirementKind = 'os' | 'arch' | 'cpu' | 'memory' | 'disk' | 'other'

export interface Requirement {
  kind: RequirementKind
  label: string
  /** null: the node cannot tell. */
  met: boolean | null
}

export type HelpItem =
  | { kind: 'link'; label: string; url: string }
  | { kind: 'action'; label: string; engine: string; action: EngineAction }
  | { kind: 'command'; label: string; command: string }

export interface Engine {
  id: string
  name: string
  description: string
  status: EngineStatus
  detail?: string
  /** New dens use it when the create request names no engine. */
  default: boolean
  /** Only while the node has no default engine, and never on the default one. */
  recommended?: boolean
  isolations: string[] | null
  /** Isolation of a create that names none (runc or runsc), while running. */
  default_isolation?: string
  /** Dens on this engine. */
  dens?: DenCounts
  /** The dens whose container is in another engine than the one in use, for each engine (node feature den_forget). */
  other_engines?: OtherEngine[]
  endpoint?: string
  /** The engine takes calls and does not answer them since then. status is not_found or error, detail tells what to do. */
  no_answer_since?: string
  actions: EngineAction[]
  /** While busy, and the failed action with status "error". */
  progress?: Progress
  /** Queued or running job of install, start or set_default. */
  job_id?: string
  requirements?: Requirement[]
  /** VM size of the builtin engine (macOS). Absent where the engine shares the host. */
  resources?: EngineResources
  /** This machine (builtin), for limits and display. */
  host?: Capacity
  help?: HelpItem[]
  /** The gVisor that Knoll can add to this Docker engine (node feature engine_gvisor). */
  gvisor?: EngineGVisor
  /** builtin, once installed: the component versions, gVisor first. */
  versions?: EngineVersion[]
  /** builtin, with versions: the automatic gVisor update. */
  auto_update?: EngineAutoUpdate
}

export interface OtherEngine {
  dens: number
  /** Its last known endpoint. Only on the local hub. */
  endpoint?: string
}

export interface EngineActionRequest {
  action: EngineAction
  endpoint?: string
  resources?: EngineResources
  /** set_isolation: runc, runsc or auto. */
  isolation?: string
  /** set_auto_update: the new value of engine_auto_update. */
  auto_update?: boolean
}

export type ImageState = 'missing' | 'queued' | 'downloading' | 'loading' | 'building' | 'ready' | 'outdated' | 'error'
export type ImageSource = 'release' | 'build'
export type ImageAction = 'prepare' | 'cancel' | 'remove' | 'dismiss'

/** GET /api/v1/images: a knoll image on one engine. */
export interface ImageStatus {
  engine: string
  kind: DenKind
  /** knoll/<kind>:<version> */
  ref: string
  version: string
  status: ImageState
  /** Size on the engine (ready). */
  size_bytes?: number
  /** Size of the release tarball. */
  download_bytes?: number
  source?: ImageSource
  /** Of the running job. */
  progress?: Progress
  error?: string
  /** Queued or running job (download, load or build). */
  job_id?: string
  /** Seconds of the last build of this version on this engine; absent when unknown. */
  build_secs?: number
  /** Sources that can prepare the image now, best first. */
  available_sources: ImageSource[] | null
  /** Why release is not one of the available sources. */
  release_detail?: string
  old_versions?: string[]
  used_by?: string[]
  actions: ImageAction[] | null
}

export interface ImageActionRequest {
  action: ImageAction
  /** Empty: the default engine. */
  engine?: string
  /** Empty: the image_source setting. */
  source?: ImageSource
}

export interface PrepareEngine {
  id: string
  resources?: EngineResources
  make_default?: boolean
}

/** POST /api/v1/prepare: queue the jobs that set up a runtime and its knoll images. */
export interface PrepareRequest {
  /** Absent: the default engine. */
  engine?: PrepareEngine
  /** Ready images are skipped. */
  images: DenKind[]
  /** Empty: the image_source setting. */
  source?: ImageSource
}

/** POST /api/v1/prepare: the jobs of the prepare, in run order. */
export interface PrepareResponse {
  jobs: Job[] | null
}

export type JobKind = 'runtime' | 'image_download' | 'image_load' | 'image_build' | 'app_update' | 'recording' | 'den_clone'
export type JobState = 'queued' | 'running' | 'done' | 'failed' | 'canceled'
export type JobAction = 'cancel' | 'retry'

/** GET /api/v1/jobs: one long task of a node. */
export interface Job {
  id: string
  kind: JobKind
  /** Short, for example "Build Desktop image". */
  title: string
  node_id: string
  /** Runtime and image jobs. */
  engine?: string
  /** The image kind, the version, the recording id of a recording job, or the clone id of a den_clone job. */
  target: string
  /** Recording jobs: the den that is recorded. den_clone jobs: the source den, or the clone on the node that receives it. */
  den_id?: string
  state: JobState
  /** While running; the last one after the end. */
  progress?: Progress
  created_at: string
  /** When a retry put the job back in the queue. */
  queued_at?: string
  started_at?: string
  finished_at?: string
  error?: string
  actions: JobAction[] | null
}

// Den clone (internal/model/clone.go)

export type CloneRootFS = 'keep' | 'drop'
export type CloneRole = 'source' | 'target'
export type CloneSectionName = 'rootfs' | 'home'
export type CloneStateName = 'receiving' | 'finished'
export type CloneProblemCode =
  | 'state'
  | 'needs_relay'
  | 'other_team'
  | 'needs_upgrade'
  | 'engine_not_ready'
  | 'isolation'
  | 'arch_mismatch'
  | 'image_missing'
  | 'resources'
  | 'disk'
  | 'name_taken'
  | 'secret_files_pending'
  | 'nothing_to_clone'
  | 'live_unsupported'
  | 'quota_exceeded'
  | 'temporary'
/** CloneProblem.code of the warnings of a clone plan: the model.CloneWarn* constants of internal/model/clone.go. */
export type CloneWarningCode = 'downtime' | 'live' | 'not_copied' | 'root_fs_drop' | 'recording' | 'temporary'

/** Body of POST /api/v1/dens/{id}/clone. */
export interface CloneRequest {
  /** Absent or this node's relay id: this node. Else the relay node id of the target (same team). */
  node?: string
  /** Absent: the source engine on the same node, the default engine on another node. */
  engine?: string
  /** Absent: the source isolation when the target engine has it, else its default. On another node: the target default, or runsc when the source uses it; never runc from the source. */
  isolation?: string
  /** Absent: <name>-copy, then <name>-copy-2, ... */
  name?: string
  /** Absent fields keep the source value. */
  resources?: Resources
  /** Absent: keep. */
  root_fs?: CloneRootFS
  /** Copy a running source without a stop; files in /home/knoll can change during the copy. */
  live?: boolean
  /** The clone is deleted when it stops (node feature delete_on_stop). It never gets this setting from the source. */
  delete_on_stop?: boolean
}

/** 202 answer of POST /api/v1/dens/{id}/clone. */
export interface CloneResponse {
  /** The den_clone job on the source node. */
  job: Job
  /** The clone in state creating; on another node only id and name until the target node prepared it. */
  clone: Den
}

/** Den.clone: the den takes part in a running clone job. */
export interface DenClone {
  role: CloneRole
  /** The job on the source node. */
  job_id?: string
  /** The other den id. */
  peer: string
  /** The other node (relay id), when it is another node. */
  node?: string
}

/** GET /api/v1/dens/{id}/clone/source. Sizes are raw bytes. */
export interface CloneSource {
  den: Den
  link_scoped: boolean
  arch: string
  home_volume: boolean
  rootfs_bytes: number
  image_bytes: number
  /** -1: unknown. */
  home_bytes: number
  ports: Port[] | null
  secret_files: number
}

/** Body of POST /api/v1/clones/check on the target node. */
export interface CloneCheckRequest {
  source: CloneSource
  request: CloneRequest
}

/** A blocker or a warning of a clone plan. */
export interface CloneProblem {
  code: CloneProblemCode | CloneWarningCode
  message: string
  /** image_missing. */
  kind?: DenKind
  /** image_missing, engine_not_ready. */
  engine?: string
}

/** Answer of POST /api/v1/clones/check. The clone call checks again and decides. */
export interface ClonePlan {
  engine: string
  isolation: string
  name: string
  transfer_bytes: number
  /** 0: the source does not stop. */
  downtime_sec: number
  steps: string[] | null
  blockers: CloneProblem[] | null
  warnings: CloneProblem[] | null
}

/** Body of POST /api/v1/clones (relay to the target node). */
export interface CloneManifest {
  clone_id: string
  source: string
  source_node: string
  den: Den
  managed: boolean
  env?: Record<string, string>
  home_volume: boolean
  root_fs: CloneRootFS
  /** keep: the commit ref that the rootfs section loads. */
  image_ref?: string
  arch: string
  ports: Port[] | null
  activity?: ActivitySettings
  /** Expected raw bytes per section. */
  bytes: Partial<Record<CloneSectionName, number>>
}

/** Answer of PUT /api/v1/clones/{cid}/sections/{name}: decoded bytes and their SHA-256 (hex). */
export interface CloneSection {
  name: CloneSectionName
  bytes: number
  sha256: string
}

/** Body of POST /api/v1/clones/{cid}/finish. */
export interface CloneFinish {
  sections: CloneSection[]
}

/** GET /api/v1/clones/{cid}. */
export interface CloneState {
  id: string
  state: CloneStateName
}

// Screen recordings (internal/model/recording.go)

export type RecordFormat = 'mp4' | 'webm'
/** node: a file on the node host, written by the node. local: a file on the user's machine, written by the local hub. */
export type RecordWhere = 'node' | 'local'
export type RecordingState = 'running' | 'done' | 'failed'
export type StopReason = 'user' | 'max_duration' | 'max_size' | 'den_stopped' | 'restart'

export const RECORD_FPS_DEFAULT = 15
export const RECORD_FPS_MAX = 30
export const RECORD_SCALE_MIN = 0.25
export const RECORDING_ID_PREFIX = 'rec_'

/** Encoder options of a recording. An absent or zero field takes the default. */
export interface RecordOptions {
  /** mp4 (default) or webm. */
  format?: RecordFormat
  /** 1-30, default 15. */
  fps?: number
  /** 0.25-1, default 1. */
  scale?: number
  /** Stop after this time or size; absent: no limit. */
  max_duration_sec?: number
  max_bytes?: number
}

/** POST .../dens/{id}/recordings: a recording written on the node. */
export interface RecordingRequest extends RecordOptions {
  /** The default folder or one inside an allowed folder. Absent: $KNOLL_HOME/recordings/<den>. */
  dir?: string
  /** File name without the extension; may use {den}, {date} and {time}. */
  name?: string
}

/** One file of a recording. A recording that continues after a node restart gets a new part. */
export interface RecordingPart {
  path: string
  bytes: number
  duration_sec: number
  started_at: string
  ended_at?: string
}

export interface Recording extends RecordOptions {
  /** "rec_" + 12 hex. */
  id: string
  where: RecordWhere
  node_id?: string
  /** Local recordings: the hub ref of the node. */
  node_ref?: string
  den_id: string
  den_name: string
  state: RecordingState
  error?: string
  stop_reason?: StopReason
  /** The file of the first part: a node host path or a path on the user's machine. */
  path: string
  parts: RecordingPart[] | null
  width?: number
  height?: number
  /** Always false: den desktops have no audio source. */
  audio: boolean
  /** Sums of all parts. */
  bytes: number
  duration_sec: number
  started_at: string
  ended_at?: string
  /** Node recordings: the node job while it runs. */
  job_id?: string
  created_by?: string
}

/** GET and PUT /api/v1/record/folders: where the node may write recordings and screenshots. */
export interface RecordFolders {
  /** $KNOLL_HOME/recordings, read only. */
  default: string
  allowed: string[] | null
}

export interface FolderEntry {
  name: string
  path: string
}

/** A folder picker page of the node (record/folders) or of this machine (local/folders). */
export interface FolderList {
  /** The listed folder; "" lists the roots. */
  path: string
  /** The folder above path; "" when path is a root. */
  parent?: string
  roots: string[] | null
  /** The folder a dialog proposes. */
  default: string
  folders: FolderEntry[] | null
}

/** POST .../dens/{id}/screenshot: a PNG written on the node. */
export interface ScreenshotSaveRequest {
  dir?: string
  name?: string
}

export interface SavedFile {
  path: string
  bytes: number
}

/** POST /api/v1/local/recordings. `path`: a file, or a folder (ends in "/") that gets the default name; absent: the default folder. */
export interface LocalRecordingRequest extends RecordOptions {
  node: string
  den: string
  path?: string
}

/** POST /api/v1/local/screenshot. */
export interface LocalScreenshotRequest {
  node: string
  den: string
  path?: string
}

/** POST /api/v1/local/downloads: copy a part of a node recording to this machine. */
export interface LocalDownloadRequest {
  node: string
  den: string
  recording: string
  /** 1-based; absent: 1. */
  part?: number
  path?: string
}

/** POST /api/v1/local/file-downloads: one den file, or an archive of paths of one folder, to a file on this machine. */
export interface LocalFileDownloadRequest {
  node: string
  den: string
  paths: string[]
  /** Archive format; set, or more than one path: an archive. */
  format?: 'tar.gz' | 'zip'
  as_root?: boolean
  /** Absolute file path on this machine. */
  path: string
}

/** POST /api/v1/local/den-exports: the archive of a den to a file on this machine (model.LocalDenExportRequest). */
export interface LocalDenExportRequest {
  node: string
  den: string
  /** Copy a running den without a stop. */
  live?: boolean
  /** Absolute file path on this machine. */
  path: string
}

/** POST /api/v1/desktop/save-dialog (desktop app only). */
export interface SaveDialogRequest {
  title?: string
  default_dir?: string
  default_name?: string
  /** Ask for a folder instead of a file. */
  folder?: boolean
}

export interface SaveDialogResponse {
  path?: string
  canceled?: boolean
}

export type SignupMode = 'open' | 'invite' | 'closed'

export interface RelayInfo {
  name: string
  version: string
  signup: SignupMode
  plans: PlanCatalog
  /** A mail service is set up: sign-in links by email work. */
  email_login: boolean
  device_login: boolean
  /** Relay features; absent from relays older than 0.2.3. */
  api_features?: string[] | null
  /** Newest Knoll version of the relay host's channel, after a check. */
  latest?: string
  /** The secret manager; relays from 0.2.4. Store, health and detail only for the operator. */
  secrets?: SecretsInfo
  /** What the operator allows for entrances (relay feature routes). */
  entrances?: RelayEntrances
  /** The relay has no owner yet: the first signup needs its owner setup code. */
  owner_setup?: boolean
  /** The owner email of the relay has no account yet: a signup with that email needs the owner setup code. */
  owner_setup_email?: boolean
}

/** Body of POST /api/v1/upgrade (Node API) and POST /api/v1/admin/upgrade (confirm: the relay only). */
export interface UpgradeRequest {
  confirm?: boolean
  /** The newest release that the caller knows. */
  version?: string
  /** The hub sends the release files of version when the target cannot read the releases. */
  from_hub?: boolean
}

/** Answer of POST /api/v1/upgrade (Node API) and POST /api/v1/admin/upgrade. */
export interface UpgradeResponse {
  status: UpdateStatus
  job?: Job
  /** The release files that the node waits for from the hub: it cannot read the releases itself. */
  hub_files?: string[]
}

/** One Knoll of an upgrade of all (GET /api/v1/updates/all/plan, /api/v1/updates/all). */
export interface UpgradeAllTarget {
  /** "node:<id>", "relay:<url>" or "local". */
  id: string
  kind: 'node' | 'relay' | 'local'
  name: string
  /** node: its ref on the hub. relay: the profile of the operator. */
  ref?: string
  profile?: string
  /** relay: the node in the relay process, which upgrades with it. */
  node?: string
  from?: string
  to?: string
  /** The upgrade restarts a relay: its nodes and users lose it for a few seconds. */
  restarts_relay?: boolean
  state: 'pending' | 'running' | 'done' | 'skipped' | 'failed' | 'canceled'
  /** skipped: why. failed: the error. */
  reason?: string
  /** The app_update job of a node, or the update run of a relay host. */
  job?: string
  progress?: Progress
}

/** A plan (no state) or a run of the upgrade of all; the targets are in the order of the run. */
export interface UpgradeAll {
  targets: UpgradeAllTarget[]
  state?: 'running' | 'done' | 'canceled'
  started_at?: string
  ended_at?: string
}

export interface Credentials {
  email: string
  password: string
  name?: string
  invite?: string
  client?: string
  /** Owner setup code of a relay without owner (signup only). */
  setup_code?: string
}

export interface Session {
  token: string
  user: User
  expires_at: string
}

/** GET /api/v1/relay/install (relay feature install): the URLs of the install commands. */
export interface InstallInfo {
  /** The release the relay serves; absent for a development build. */
  version?: string
  script_url: string
  ps_script_url: string
  /** <relay>/releases: the --base of the install scripts. */
  release_base: string
  /** The relay checked the signed SHA256SUMS of the version. */
  ready: boolean
  error?: string
  files?: string[]
}

export interface Pairing {
  code: string
  team_id: string
  expires_at: string
}

export type ErrorCode =
  | 'not_found'
  | 'bad_request'
  | 'conflict'
  | 'quota_exceeded'
  | 'unauthorized'
  | 'forbidden'
  | 'unavailable'
  | 'internal'
  | 'email_unverified'

export const ERROR_CODES: readonly ErrorCode[] = [
  'not_found',
  'bad_request',
  'conflict',
  'quota_exceeded',
  'unauthorized',
  'forbidden',
  'unavailable',
  'internal',
  'email_unverified',
]

export type ErrorDetailKind =
  | 'image_missing'
  | 'engine_not_ready'
  | 'engine_other'
  | 'manual_update'
  | 'port_in_use'
  | 'needs_upgrade'
  | 'no_udp_relay'
  | 'missing_permission'
  | 'range_full'
  | 'mode_off'
  | 'limit'
  | 'needs_relay'
  | 'other_team'
  | 'checksum'

export interface ErrorBody {
  error: {
    code: ErrorCode
    message: string
    detail?: ErrorDetailKind
    kind?: DenKind
    engine?: string
    command?: string
    /** manual_update: a GitHub token on the node lets it upgrade from here. */
    needs_token?: boolean
    /** manual_update: the upgrade needs root; root access set up once on that machine removes the reason. */
    root_setup?: boolean
    /** port_in_use: a free local port. */
    suggested_port?: number
    /** missing_permission: the action that the caller needs. */
    permission?: string
  }
}

// Relay operator (admin API)

/** GET /api/v1/admin/users. */
export interface AdminUser {
  user: User
  disabled: boolean
  operator: boolean
  teams: number
  last_seen_at?: string
}

/** GET /api/v1/admin/usage: totals of the whole relay. */
export interface AdminUsage {
  users: number
  teams: number
  nodes: number
  online_nodes: number
  dens: number
  paid_teams: number
  paid_seats: number
}

// Team secrets (internal/model/secrets.go). No type here carries a value except SecretValue.

/** Metadata of one team secret. */
export interface Secret {
  id: string
  name: string
  description: string
  tags: string[] | null
  /** The current version. */
  version: number
  /** Versions kept. */
  versions: number
  /** Bytes of the current value. */
  size: number
  /** The current value is not UTF-8 text. */
  binary: boolean
  expires_at?: string
  created_at: string
  updated_at: string
  created_by?: User
  updated_by?: User
  /** The caller's actions on the secret. */
  allowed: string[] | null
  /** Number of team members who may use the secret. */
  usable_by: number
  /** Kind of the current version. Relays before the totp feature leave it out (plain). */
  kind?: SecretKind
  /** The public part of a TOTP secret, never the seed. */
  totp?: TOTPInfo
}

/** plain: any value. totp: a TOTP seed, stored as a normalized otpauth URI (relay feature totp). */
export type SecretKind = 'plain' | 'totp'

/** The public part of a TOTP secret: shown in lists, never the seed. */
export interface TOTPInfo {
  issuer?: string
  account?: string
  /** SHA1, SHA256 or SHA512. */
  algorithm: string
  /** 6 or 8. */
  digits: number
  /** Seconds. */
  period: number
}

/** POST /api/v1/teams/{team}/secrets/{name}/otp (relay feature totp): the current code. Needs use, not read. Never holds the seed. */
export interface SecretOTP {
  name: string
  version: number
  code: string
  /** Whole seconds the code stays valid. */
  expires_in: number
  expires_at: string
  period: number
  digits: number
  /** Fewer than 3 s were left, so the relay waited for the next code. */
  waited?: boolean
}

export type SecretEncoding = 'text' | 'base64'

export interface SecretCreateRequest {
  name: string
  description?: string
  tags?: string[]
  value: string
  encoding?: SecretEncoding
  expires_at?: string
  /** plain (default) or totp (relay feature totp). A totp value is an otpauth://totp/ URI or a base32 seed. */
  kind?: SecretKind
}

/** Absent fields stay. A value makes a new version. */
export interface SecretUpdateRequest {
  description?: string
  tags?: string[]
  value?: string
  encoding?: SecretEncoding
  expires_at?: string
  clear_expiry?: boolean
  /** Kind of the new version. It needs a value. Empty keeps the current kind. */
  kind?: SecretKind
}

export interface SecretValue {
  name: string
  version: number
  encoding: SecretEncoding
  value: string
}

export interface SecretVersion {
  version: number
  size: number
  binary: boolean
  current: boolean
  created_at: string
  created_by?: User
  kind?: SecretKind
}

export interface SecretMemberAccess {
  user: User
  role: Role
  groups: string[] | null
  actions: string[] | null
}

export interface SecretAccess {
  rules: Rule[] | null
  members: SecretMemberAccess[] | null
  defaults: string[] | null
}

/** Secret audit actions (internal/model AuditCreate…). use: a node got the value for a den start. */
export type SecretAuditAction =
  | 'create'
  | 'update'
  | 'version'
  | 'restore'
  | 'reveal'
  | 'use'
  | 'use_denied'
  | 'delete'
  | 'attach'
  | 'rule_add'
  | 'rule_change'
  | 'rule_remove'
  /** A running den got the value in its clipboard, in a file, or typed. The detail holds the path or the den. */
  | 'use_clipboard'
  | 'use_file'
  | 'use_type'
  /** A person got the current code of a TOTP secret. */
  | 'otp_show'

export interface SecretAuditEntry {
  id: number
  at: string
  team_id: string
  /** A name, or a rule resource like secret:* or secret-tag:prod. */
  secret: string
  action: SecretAuditAction
  version?: number
  user?: User
  node_id?: string
  den_id?: string
  from?: string
  detail?: string
}

/** One secret on a den: an environment variable (env) or a file (file). Version 0: the current one. */
export interface SecretRef {
  secret: string
  version?: number
  env?: string
  file?: string
}

export interface DenSecretsRequest {
  secrets: SecretRef[]
}

/** clipboard: the clipboard of a desktop den. file: a file, mode 0600. type: typed on the display. */
export type SecretUseAction = 'clipboard' | 'file' | 'type'

/** POST /api/v1/dens/{id}/secrets/use (node feature secret_use, through a relay). Needs use on the den and on the secret. */
export interface SecretUseRequest {
  secret: string
  /** Empty: the team of the den, the only team that works. */
  team?: string
  action: SecretUseAction
  /** File action. Empty: /tmp/knoll-secret-<name>. */
  path?: string
  /** File action: 0 keeps the file, else 5 to 86400. */
  delete_after_sec?: number
  /** Clipboard action: 0 keeps the value, else 5 to 86400. */
  clear_after_sec?: number
  /** TOTP secret (relay feature totp): otp (the code, the default) or secret (the stored otpauth URI). Plain secrets ignore it. */
  value?: SecretUseValue
}

/** What a use of a TOTP secret puts into the den: the current code or the stored URI. */
export type SecretUseValue = 'otp' | 'secret'

/** The answer of a secret use. It never holds the value. */
export interface SecretUseResult {
  secret: string
  version: number
  action: SecretUseAction
  path?: string
  mode?: string
  owner?: string
  delete_at?: string
  clear_at?: string
  /** Type action: the keys typed. */
  keys?: number
  /** otp or secret for a TOTP secret. Absent for a plain secret. */
  value?: SecretUseValue
  /** When the code expires (value otp). */
  expires_at?: string
}

/** ok: Ready. locked: the file store waits for its passphrase. missing_key: secrets but no key. error: the store does not open. */
export type SecretsHealth = 'ok' | 'locked' | 'missing_key' | 'error' | 'off'

export interface SecretsInfo {
  enabled: boolean
  /** The store is set up and waits for the operator's passphrase; relays from 0.2.17, for everyone. */
  locked?: boolean
  store?: string
  health?: SecretsHealth
  detail?: string
}

/** GET /api/v1/admin/secrets (relay operator). Never holds key material or a passphrase. */
export interface SecretsStoreStatus {
  enabled: boolean
  /** The store kind in use: file, file:plain, keychain, dpapi, secret-service, systemd-creds. */
  store: string
  /** The setting that applies now: the stored value, else the flag. */
  setting: string
  /** The --secrets-store flag; "auto" when none is set. Relays from 0.2.5. */
  setting_flag?: string
  /** relay.db holds the store setting, and it replaces the flag. Relays from 0.2.5. */
  setting_stored?: boolean
  health: SecretsHealth
  detail: string
  /** Where the master key is, in plain words. */
  location?: string
  /** The file store with the unlock model: Lock now and Unlock apply. Relays from 0.2.5. */
  unlock?: boolean
  key_id: string
  keys: number
  /** When the current master key was made. */
  created_at?: string
  /** When the relay made its first master key. */
  key_made_at?: string
  /** The last rotation; absent when the key was never rotated. */
  rotated_at?: string
  secrets: number
  versions: number
  warning?: string
  /** The last clock check of the relay (relay feature totp). Absent: no check ran yet. */
  clock?: ClockCheck
}

/** The relay clock compared with the HTTP Date header of its release source. */
export interface ClockCheck {
  checked_at: string
  /** The host that sent the Date header. */
  source: string
  /** Relay clock minus source clock, in milliseconds. The Date header has a resolution of 1 s. */
  offset_ms: number
  /** The offset is at most 5 s. */
  ok: boolean
  /** The check failed: the offset is unknown. */
  error?: string
}

/** One-time root commands on the relay host; after them the store is available. */
export interface SecretsHostSteps {
  text: string
  /** One command per line. */
  commands: string
}

/** One store of GET /api/v1/admin/secrets/stores. */
export interface SecretsStoreOption {
  /** auto, file, file:plain, keychain, dpapi, secret-service, systemd-creds. */
  kind: string
  available: boolean
  /** Why the store does not work, with the next step. */
  reason?: string
  /** What to know before choosing it. */
  note?: string
  /** auto: the store that auto picks now. */
  picks?: string
  /** Choosing it needs a new passphrase. */
  passphrase?: boolean
  host_steps?: SecretsHostSteps
}

export interface SecretsStores {
  stores: SecretsStoreOption[]
}

/** POST /api/v1/admin/secrets/store. store "" uses the --secrets-store flag again. */
export interface SecretsStoreRequest {
  store: string
  passphrase?: string
  /** Required when the key moves, and when secrets exist without a loaded key. */
  confirm?: boolean
  /** Must be "file:plain" to choose the store without encryption. */
  confirm_plain?: string
}

/** A master key ring sealed with a passphrase (POST /api/v1/admin/secrets/export). */
export interface SecretsBackup {
  /** knoll-secrets-backup-1 */
  format: string
  created_at: string
  key_ids: string[]
  kdf: string
  time: number
  memory_kib: number
  threads: number
  salt: string
  nonce: string
  ciphertext: string
}

/** POST /api/v1/admin/users: a verified user without a password. */
export interface AdminUserCreateRequest {
  email: string
  name?: string
  /** Team id or slug. Without it the user gets an own team. */
  team?: string
  role?: Role
}

/** POST /api/v1/admin/teams (relay feature teams_admin). */
export interface AdminTeamCreateRequest {
  name: string
  /** Empty: made from the name. */
  slug?: string
  /** A user id or an email. Empty: the caller. */
  owner_id?: string
}

/** A one-time login link: valid 7 days, works one time, confirms the email. */
export interface AdminLoginLink {
  user?: AdminUser
  login_link: string
  expires_at: string
}

/** What a user delete does to one team of the user. */
export type AdminOnDelete = 'leave' | 'delete' | 'blocked'

export interface AdminUserTeam {
  id: string
  slug: string
  name: string
  role: Role
  members: number
  nodes: number
  dens: number
  on_delete: AdminOnDelete
}

/** GET /api/v1/admin/users/{id}. */
export interface AdminUserDetail extends Omit<AdminUser, 'teams'> {
  no_password: boolean
  teams: AdminUserTeam[]
  /** Dens that the user created. */
  dens: number
}

/** GET /api/v1/admin/teams. */
export interface AdminTeam extends Team {
  /** Absent from relays older than the manage feature. */
  owners?: User[]
  /** The override of the relay default limits (relay feature entrance_limits). Absent or null: the defaults apply. */
  entrance_limits?: EntranceLimits | null
}

/** PATCH /api/v1/admin/teams/{team}. An absent field keeps the value. entrance_limits null clears the override. */
export interface AdminTeamRequest {
  name?: string
  entrance_limits?: EntranceLimits | null
}

/** GET and PATCH /api/v1/admin/settings. */
export interface AdminSettings {
  /** The signup mode that applies now. */
  signup: SignupMode
  /** The --signup flag. */
  signup_flag: SignupMode
  /** A stored value replaces the flag. */
  signup_stored: boolean
  public_url: string
  owner_email: string
  plans: boolean
}

/** PATCH /api/v1/admin/settings: signup "" removes the stored value. */
export interface AdminSettingsRequest {
  signup?: SignupMode | ''
}

/** GET /api/v1/agents (local listener): the AI agent harnesses of this machine. */
export interface AgentList {
  /** The Knoll version of the skills. */
  version: string
  /** The knoll binary that the MCP entries run. */
  command: string
  auto_update: boolean
  skills: AgentSkill[]
  harnesses: AgentHarness[]
}

export interface AgentSkill {
  name: string
  description: string
}

export interface AgentHarness {
  id: string
  name: string
  found: boolean
  found_at?: string
  /** Missing: the harness has no skills support. */
  skills?: AgentSkills
  /** Missing: the harness has no MCP support. */
  mcp?: AgentMCP
}

export type AgentSkillsState = 'none' | 'installed' | 'outdated' | 'partial'

export interface AgentSkills {
  dir: string
  state: AgentSkillsState
  installed: number
  total: number
  version?: string
  /** Knoll installed the skills for this harness. */
  owned: boolean
  /** Other harnesses that read the same folder. */
  shared_with?: string[]
  /** Skill folders with the Knoll marker. */
  paths?: string[]
}

export type AgentMCPState = 'none' | 'installed' | 'differs' | 'error'

export interface AgentMCP {
  file: string
  format: 'json' | 'jsonc' | 'toml' | 'yaml'
  key: string
  state: AgentMCPState
  /** Knoll wrote the entry that is in the file. */
  owned: boolean
  command?: string
  error?: string
}

export interface AgentInstallRequest {
  skills?: boolean
  mcp?: boolean
}

export interface AgentChange {
  harness: string
  action: 'backup' | 'set_mcp' | 'remove_mcp' | 'install_skill' | 'remove_skill' | 'keep_skills' | 'keep_mcp'
  path: string
  detail?: string
}

export interface AgentResult {
  changes: AgentChange[]
  list: AgentList
}

/** A metric key of MetricNote.metric (internal/model/metrics.go). */
export type MetricKey = 'cpu' | 'memory' | 'network' | 'block_io' | 'pids' | 'disk' | 'host_cpu' | 'engine'

/** How a metric differs on this den or node, or why it is missing. The node writes the text. */
export interface MetricNote {
  /** A MetricKey. */
  metric: string
  /** The metric has no value here: the tile shows "—". */
  missing?: boolean
  text: string
}

/** The latest sample of one den (GET /api/v1/metrics/current of a node). */
export interface DenUsage {
  den_id: string
  name: string
  kind: DenKind
  engine: string
  isolation: string
  state: DenState
  /** Time of the sample. The zero time: no sample yet (the den does not run). */
  at: string
  /** Cores used, averaged since the last sample. */
  cpu: number
  /** CPU limit in cores. 0: no limit (node_cpus applies). */
  cpu_limit: number
  node_cpus: number
  /** Working set in bytes. */
  memory: number
  /** Bytes; the engine memory when there is no limit. */
  memory_limit: number
  net_rx: number
  net_tx: number
  net_rx_rate: number
  net_tx_rate: number
  block_read: number
  block_write: number
  block_read_rate: number
  block_write_rate: number
  pids: number
  disk_rw: number
  disk_home: number
  disk_image: number
  disk_at?: string
  vnc_clients: number
  port_conns: number
  recording_cpu?: number
  recording_memory?: number
  last_active_at?: string
  notes?: MetricNote[] | null
}

/** The share of one engine in NodeUsage. */
export interface EngineUsage {
  id: string
  cpus: number
  memory: number
  dens: number
  cpu: number
  memory_used: number
  disk_free: number
  images: number
  containers: number
  volumes: number
}

/** The latest sample of the node. */
export interface NodeUsage {
  node_id: string
  at: string
  os: string
  cpus: number
  cpu: number
  load1: number
  load5: number
  load15: number
  uptime_sec: number
  memory: number
  memory_total: number
  disk_total: number
  disk_free: number
  net_rx_rate: number
  net_tx_rate: number
  dens: number
  dens_cpu: number
  dens_memory: number
  engine_cpu: number
  engine_memory: number
  knoll_cpu: number
  knoll_memory: number
  engines: EngineUsage[] | null
  notes?: MetricNote[] | null
}

/** GET /api/v1/metrics/current of a node. */
export interface MetricsCurrent {
  node: NodeUsage
  dens: DenUsage[] | null
}

/** One step of a history: averages over the step, the *_max fields the highest sample. */
export interface MetricPoint {
  t: string
  cpu: number
  cpu_max: number
  memory: number
  memory_max: number
  net_rx_rate: number
  net_tx_rate: number
  block_read_rate: number
  block_write_rate: number
  pids: number
  /** Den: rw + home; node: used bytes of the disk. */
  disk: number
  /** Node only. */
  dens?: number
}

/** GET /api/v1/metrics/dens/{id} and /api/v1/metrics/node. */
export interface MetricHistory {
  den_id?: string
  node_id: string
  from: string
  to: string
  /** Seconds. */
  step: number
  cpu_limit: number
  memory_limit: number
  points: MetricPoint[] | null
  notes?: MetricNote[] | null
}

/** One process of GET /api/v1/metrics/dens/{id}/processes. */
export interface ProcessUsage {
  pid: number
  user: string
  name: string
  command: string
  state: string
  /** Cores, over about 1 s. */
  cpu: number
  /** Resident bytes. */
  memory: number
}

/** GET /api/v1/metrics/dens/{id}/processes. */
export interface ProcessList {
  at: string
  total: number
  processes: ProcessUsage[] | null
}

/** One node in the hub list GET /api/v1/metrics/current. */
export interface NodeUsageEntry {
  node: NodeUsage
  node_ref: string
  node_name: string
  profile?: string
  team_id?: string
  team_name?: string
  via: string
}

/** One den in the hub list GET /api/v1/metrics/current. */
export interface DenUsageEntry {
  usage: DenUsage
  node_ref: string
  node_id: string
  node_name: string
  profile?: string
  team_id?: string
  team_name?: string
  via: string
}

/** A node that the hub could not read. */
export interface MetricsListError {
  node_ref: string
  node_name: string
  error: string
  /** Set when the node is older than the metrics feature. */
  needs_version?: string
}

/** GET /api/v1/metrics/current of a hub or a relay. */
export interface MetricsList {
  nodes: NodeUsageEntry[] | null
  dens: DenUsageEntry[] | null
  errors: MetricsListError[] | null
}

// Activity log of a den (internal/model/activity.go).

export type ActivityMode = 'basic' | 'detailed'
export type ActivityGroup = 'lifecycle' | 'commands' | 'files' | 'ports' | 'display' | 'secrets' | 'input' | 'log'
export type ActivityResult = 'ok' | 'error' | 'denied'

/** Every group in display order: the filter chips. */
export const ACTIVITY_GROUPS: readonly ActivityGroup[] = ['lifecycle', 'commands', 'files', 'ports', 'display', 'secrets', 'input', 'log']

/** Who did an action. */
export interface ActivityActor {
  kind: 'user' | 'local' | 'node' | 'relay'
  id?: string
  email?: string
  /** API token name, when the call used one. */
  token?: string
  /** ui, cli, mcp, api (reported by the client). */
  client?: string
  /** The AI agent harness of an MCP call, for example "claude-code". */
  agent?: string
  /** Short text for lists, for example "CLI via ana@example.com". */
  label: string
}

/** One entry of the activity log. */
export interface ActivityEvent {
  seq: number
  time: string
  den: string
  group: ActivityGroup
  action: string
  /** Detailed-mode entry: needs manage to read. */
  detailed?: boolean
  actor: ActivityActor
  /** local, relay or node. */
  via: string
  relay?: string
  ip?: string
  request_id?: string
  /** The terminal or display connection of the entry. */
  session?: string
  target?: string
  result: ActivityResult
  error?: string
  text: string
  details?: Record<string, unknown>
  hash: string
}

/** GET .../activity: entries newest first. */
export interface ActivityPage {
  events: ActivityEvent[] | null
  /** Cursor for older entries; 0 or absent when there are none. */
  before?: number
  /** Newest seq of the log (pass as ?after= to follow). */
  latest: number
}

export interface ActivitySettings {
  mode: ActivityMode
  /** Detailed mode also stores clipboard text. */
  clipboard_text?: boolean
  basic_retention_days: number
  basic_max_mb: number
  detailed_retention_days: number
  detailed_max_mb: number
}

/** PUT .../activity/settings and PUT /api/v1/activity/defaults. Absent fields keep their value. */
export type ActivitySettingsRequest = Partial<ActivitySettings>

/** Measured disk use of detailed mode. */
export interface ActivityEstimate {
  desktop_mb_per_hour: number
  terminal_mb_per_hour: number
}

/** GET .../activity/status. */
export interface ActivityStatus {
  den: string
  settings: ActivitySettings
  defaults: ActivitySettings
  /** True while detailed entries are written. */
  capturing: boolean
  /** Why detailed logging stopped: disk_low, cap_reached. */
  paused?: 'disk_low' | 'cap_reached' | ''
  paused_message?: string
  basic_bytes: number
  detailed_bytes: number
  events: number
  oldest?: string
  latest: number
  head?: string
  disk_free_pct: number
  estimate: ActivityEstimate
  /** The den is deleted; the log stays 7 days. */
  deleted_at?: string
}

/** One hash chain of a log: basic, detailed or log. Retention and deletes remove the oldest entries. */
export interface ActivityChain {
  name: string
  /** First kept position (1-based). */
  first: number
  last: number
  /** Entries before `first` that retention or a delete removed. */
  removed: number
  anchor: string
  head: string
}

/** GET .../activity/verify: the check of every hash chain. */
export interface ActivityVerify {
  ok: boolean
  checked: number
  latest: number
  chains: ActivityChain[] | null
  /** Seq of the first entry that does not match; 0 when OK. */
  broken_at?: number
  problem?: string
}

/** POST /api/v1/route-logins: open redirect to sign in to the route. */
export interface RouteLoginResponse {
  redirect: string
  name: string
  den: string
  port: number
  team_name: string
}
