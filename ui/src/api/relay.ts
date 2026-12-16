import type { ApiClient } from './client'
import type { EntranceSettings, EntranceSettingsRequest } from './entrances'
import type {
  AdminLoginLink,
  AdminSettings,
  AdminSettingsRequest,
  AdminTeam,
  AdminTeamCreateRequest,
  AdminTeamRequest,
  AdminUsage,
  AdminUser,
  AdminUserCreateRequest,
  AdminUserDetail,
  APIToken,
  APITokenRequest,
  BillingInfo,
  Den,
  CreateTeamRequest,
  Credentials,
  DeviceInfo,
  RouteLoginResponse,
  Group,
  InstallInfo,
  GroupRequest,
  Invite,
  InviteInfo,
  InviteRequest,
  LoginToken,
  Me,
  Member,
  NodeSummary,
  Pairing,
  RelayInfo,
  Role,
  Rule,
  RuleRequest,
  Secret,
  SecretAccess,
  SecretAuditEntry,
  SecretCreateRequest,
  SecretOTP,
  SecretsBackup,
  SecretsStoreRequest,
  SecretsStores,
  SecretsStoreStatus,
  SecretUpdateRequest,
  SecretValue,
  SecretVersion,
  Session,
  SessionInfo,
  TagsRequest,
  Team,
  UpdateStatus,
  UpgradeResponse,
  UpdateTeamRequest,
  URLResponse,
  User,
} from './types'

const seg = encodeURIComponent

/**
 * The Relay API. In the relay context it calls the relay directly (prefix "").
 * On a local hub it goes through `/api/v1/profiles/{name}/relay` with that
 * profile's session.
 */
export class RelayApi {
  private readonly client: ApiClient
  /** Path prefix before "/api/v1/...". */
  readonly prefix: string
  /** Base URL of the relay, for links and CLI commands. */
  readonly relayUrl: string
  /** The profile on a local hub; undefined in the relay context. */
  readonly profile?: string

  constructor(client: ApiClient, relayUrl: string, profile?: string) {
    this.client = client
    this.relayUrl = relayUrl.replace(/\/+$/, '')
    this.profile = profile
    this.prefix = profile === undefined ? '' : `/api/v1/profiles/${seg(profile)}/relay`
  }

  private call<T>(method: string, path: string, body?: unknown, headers?: Record<string, string>) {
    // A dead profile session must not send the local UI back to its boot page.
    return this.client.request<T>(method, this.prefix + path, { body, headers, quiet401: this.profile !== undefined })
  }

  private async list<T>(path: string, headers?: Record<string, string>): Promise<T[]> {
    return (await this.call<T[] | null>('GET', path, undefined, headers)) ?? []
  }

  // Relay and auth

  info() {
    return this.client.request<RelayInfo>('GET', `${this.prefix}/api/v1/relay/info`, { quiet401: true })
  }
  me() {
    return this.call<Me>('GET', '/api/v1/me')
  }
  updateMe(name: string) {
    return this.call<User>('PATCH', '/api/v1/me', { name })
  }
  signup(c: Credentials) {
    return this.client.request<Session>('POST', `${this.prefix}/api/v1/auth/signup`, { body: c, quiet401: true })
  }
  login(c: Credentials) {
    return this.client.request<Session>('POST', `${this.prefix}/api/v1/auth/login`, { body: c, quiet401: true })
  }
  logout() {
    return this.client.request<void>('POST', `${this.prefix}/api/v1/auth/logout`, { quiet401: true })
  }
  emailLink(email: string) {
    return this.client.request<void>('POST', `${this.prefix}/api/v1/auth/email-link`, { body: { email }, quiet401: true })
  }
  emailLinkVerify(token: string) {
    return this.client.request<Session>('POST', `${this.prefix}/api/v1/auth/email-link/verify`, {
      body: { token },
      quiet401: true,
    })
  }
  /** With a token: confirms the email. Without one (signed in): sends the email again. */
  verifyEmail(token: string) {
    return this.client.request<void>('POST', `${this.prefix}/api/v1/auth/verify-email`, { body: { token }, quiet401: true })
  }
  deviceInfo(code: string) {
    return this.call<DeviceInfo>('GET', `/api/v1/auth/device?code=${seg(code)}`)
  }
  deviceApprove(code: string, approve: boolean) {
    return this.call<void>('POST', '/api/v1/auth/device/approve', { user_code: code, approve })
  }
  /** A one-time sign-in to a relay route (relay feature routes). */
  routeLogin(entrance: string, ret: string) {
    return this.call<RouteLoginResponse>('POST', '/api/v1/route-logins', { entrance, return: ret })
  }
  loginToken() {
    return this.call<LoginToken>('POST', '/api/v1/auth/login-tokens')
  }
  changePassword(current: string, next: string) {
    return this.call<void>('POST', '/api/v1/auth/password', { current, new: next })
  }
  sessions() {
    return this.list<SessionInfo>('/api/v1/sessions')
  }
  revokeSession(id: string) {
    return this.call<void>('DELETE', `/api/v1/sessions/${seg(id)}`)
  }
  tokens() {
    return this.list<APIToken>('/api/v1/tokens')
  }
  createToken(req: APITokenRequest) {
    return this.call<APIToken>('POST', '/api/v1/tokens', req)
  }
  revokeToken(id: string) {
    return this.call<void>('DELETE', `/api/v1/tokens/${seg(id)}`)
  }

  // Invites (the token is the secret; no session needed to read one)

  inviteInfo(token: string) {
    return this.client.request<InviteInfo>('GET', `${this.prefix}/api/v1/invites/${seg(token)}`, { quiet401: true })
  }
  acceptInvite(token: string) {
    return this.call<Team>('POST', `/api/v1/invites/${seg(token)}/accept`)
  }

  // Teams

  teams() {
    return this.list<Team>('/api/v1/teams')
  }
  createTeam(req: CreateTeamRequest) {
    return this.call<Team>('POST', '/api/v1/teams', req)
  }
  team(team: string) {
    return this.call<Team>('GET', teamPath(team))
  }
  updateTeam(team: string, req: UpdateTeamRequest) {
    return this.call<Team>('PATCH', teamPath(team), req)
  }
  deleteTeam(team: string) {
    return this.call<void>('DELETE', teamPath(team))
  }
  members(team: string) {
    return this.list<Member>(`${teamPath(team)}/members`)
  }
  updateMember(team: string, user: string, role: Role) {
    return this.call<Member>('PATCH', `${teamPath(team)}/members/${seg(user)}`, { role })
  }
  removeMember(team: string, user: string) {
    return this.call<void>('DELETE', `${teamPath(team)}/members/${seg(user)}`)
  }
  invites(team: string) {
    return this.list<Invite>(`${teamPath(team)}/invites`)
  }
  createInvite(team: string, req: InviteRequest) {
    return this.call<Invite>('POST', `${teamPath(team)}/invites`, req)
  }
  revokeInvite(team: string, id: string) {
    return this.call<void>('DELETE', `${teamPath(team)}/invites/${seg(id)}`)
  }
  groups(team: string) {
    return this.list<Group>(`${teamPath(team)}/groups`)
  }
  createGroup(team: string, req: GroupRequest) {
    return this.call<Group>('POST', `${teamPath(team)}/groups`, req)
  }
  updateGroup(team: string, id: string, req: GroupRequest) {
    return this.call<Group>('PATCH', `${teamPath(team)}/groups/${seg(id)}`, req)
  }
  deleteGroup(team: string, id: string) {
    return this.call<void>('DELETE', `${teamPath(team)}/groups/${seg(id)}`)
  }
  rules(team: string) {
    return this.list<Rule>(`${teamPath(team)}/rules`)
  }
  createRule(team: string, req: RuleRequest) {
    return this.call<Rule>('POST', `${teamPath(team)}/rules`, req)
  }
  updateRule(team: string, id: string, req: RuleRequest) {
    return this.call<Rule>('PUT', `${teamPath(team)}/rules/${seg(id)}`, req)
  }
  deleteRule(team: string, id: string) {
    return this.call<void>('DELETE', `${teamPath(team)}/rules/${seg(id)}`)
  }
  createPairing(team: string) {
    return this.call<Pairing>('POST', `${teamPath(team)}/pairings`)
  }
  /** The install commands of the relay (relay feature install). */
  installInfo() {
    return this.call<InstallInfo>('GET', '/api/v1/relay/install')
  }
  billing(team: string) {
    return this.call<BillingInfo>('GET', `${teamPath(team)}/billing`)
  }
  checkout(team: string, seats: number) {
    return this.call<URLResponse>('POST', `${teamPath(team)}/billing/checkout`, { seats })
  }
  portal(team: string) {
    return this.call<URLResponse>('POST', `${teamPath(team)}/billing/portal`)
  }

  // Team secrets (relays from 0.2.4). No list or metadata answer carries a value.

  secrets(team: string) {
    return this.list<Secret>(`${teamPath(team)}/secrets`)
  }
  secret(team: string, name: string) {
    return this.call<Secret>('GET', secretPath(team, name))
  }
  createSecret(team: string, req: SecretCreateRequest) {
    return this.call<Secret>('POST', `${teamPath(team)}/secrets`, req)
  }
  updateSecret(team: string, name: string, req: SecretUpdateRequest) {
    return this.call<Secret>('PATCH', secretPath(team, name), req)
  }
  deleteSecret(team: string, name: string) {
    return this.call<void>('DELETE', secretPath(team, name))
  }
  /** The value; the relay writes a reveal entry to the audit log. Version 0: the current one. */
  revealSecret(team: string, name: string, version = 0) {
    return this.call<SecretValue>('POST', `${secretPath(team, name)}/reveal`, version ? { version } : {})
  }
  /** The current code of a TOTP secret (relay feature totp). Needs use. The relay writes an otp_show entry to the audit log. */
  secretOTP(team: string, name: string) {
    return this.call<SecretOTP>('POST', `${secretPath(team, name)}/otp`, {})
  }
  secretVersions(team: string, name: string) {
    return this.list<SecretVersion>(`${secretPath(team, name)}/versions`)
  }
  restoreSecret(team: string, name: string, version: number) {
    return this.call<Secret>('POST', `${secretPath(team, name)}/versions/${version}/restore`)
  }
  secretAccess(team: string, name: string) {
    return this.call<SecretAccess>('GET', `${secretPath(team, name)}/access`)
  }
  createSecretRule(team: string, name: string, req: RuleRequest) {
    return this.call<Rule>('POST', `${secretPath(team, name)}/rules`, req)
  }
  updateSecretRule(team: string, name: string, id: string, req: RuleRequest) {
    return this.call<Rule>('PUT', `${secretPath(team, name)}/rules/${seg(id)}`, req)
  }
  deleteSecretRule(team: string, name: string, id: string) {
    return this.call<void>('DELETE', `${secretPath(team, name)}/rules/${seg(id)}`)
  }
  secretAudit(team: string, name: string, limit = 200) {
    return this.list<SecretAuditEntry>(`${secretPath(team, name)}/audit?limit=${limit}`)
  }

  // Nodes of one team (X-Knoll-Team picks the team)

  nodes(team: string) {
    return this.list<NodeSummary>('/api/v1/nodes', teamHeader(team))
  }
  dens(team: string, node: string) {
    return this.list<Den>(`/api/v1/nodes/${seg(node)}/api/v1/dens`, teamHeader(team))
  }
  updateNode(team: string, node: string, req: TagsRequest) {
    return this.call<NodeSummary>('PATCH', `/api/v1/nodes/${seg(node)}`, req, teamHeader(team))
  }
  forgetNode(team: string, node: string) {
    return this.call<void>('DELETE', `/api/v1/nodes/${seg(node)}`, undefined, teamHeader(team))
  }
  updateDen(team: string, node: string, den: string, req: TagsRequest) {
    return this.call<Den>('PATCH', `/api/v1/nodes/${seg(node)}/dens/${seg(den)}`, req, teamHeader(team))
  }

  // Relay operator

  adminUsers() {
    return this.list<AdminUser>('/api/v1/admin/users')
  }
  adminUser(id: string) {
    return this.call<AdminUserDetail>('GET', `/api/v1/admin/users/${seg(id)}`)
  }
  /** Creates a user without a password and returns a one-time login link. */
  adminCreateUser(req: AdminUserCreateRequest) {
    return this.call<AdminLoginLink>('POST', '/api/v1/admin/users', req)
  }
  adminSetDisabled(id: string, disabled: boolean) {
    return this.call<AdminUser>('PATCH', `/api/v1/admin/users/${seg(id)}`, { disabled })
  }
  /** Ends every session of the user, clears the password and returns a new one-time login link. */
  adminResetUser(id: string) {
    return this.call<AdminLoginLink>('POST', `/api/v1/admin/users/${seg(id)}/reset`)
  }
  adminDeleteUser(id: string) {
    return this.call<void>('DELETE', `/api/v1/admin/users/${seg(id)}`)
  }
  adminTeams() {
    return this.list<AdminTeam>('/api/v1/admin/teams')
  }
  /** Makes a team for any active user (relay feature teams_admin). */
  adminCreateTeam(req: AdminTeamCreateRequest) {
    return this.call<AdminTeam>('POST', '/api/v1/admin/teams', req)
  }
  /** A pairing code for any team (relay feature install). */
  adminCreatePairing(team: string) {
    return this.call<Pairing>('POST', `/api/v1/admin/teams/${seg(team)}/pairings`)
  }
  adminRenameTeam(team: string, name: string) {
    return this.adminUpdateTeam(team, { name })
  }
  /** entrance_limits null clears the override of the team (relay feature entrance_limits). */
  adminUpdateTeam(team: string, req: AdminTeamRequest) {
    return this.call<AdminTeam>('PATCH', `/api/v1/admin/teams/${seg(team)}`, req)
  }
  /** `user` is a user id or an email. The other owners become managers. */
  adminTransferTeam(team: string, user: string) {
    return this.call<AdminTeam>('POST', `/api/v1/admin/teams/${seg(team)}/owner`, { user })
  }
  adminDeleteTeam(team: string) {
    return this.call<void>('DELETE', `/api/v1/admin/teams/${seg(team)}`)
  }
  adminNodes() {
    return this.list<NodeSummary>('/api/v1/admin/nodes')
  }
  /** Removes the node from the team: the tunnel closes and the node token stops working. */
  adminUnlinkNode(team: string, node: string) {
    return this.call<void>('DELETE', `/api/v1/admin/nodes/${seg(team)}/${seg(node)}`)
  }
  adminUsage() {
    return this.call<AdminUsage>('GET', '/api/v1/admin/usage')
  }
  adminSettings() {
    return this.call<AdminSettings>('GET', '/api/v1/admin/settings')
  }
  adminUpdateSettings(req: AdminSettingsRequest) {
    return this.call<AdminSettings>('PATCH', '/api/v1/admin/settings', req)
  }
  /** The entrance modes, routes host, relay port range and default limits (relay feature routes). */
  adminEntrances() {
    return this.call<EntranceSettings>('GET', '/api/v1/admin/entrances')
  }
  /** Sends only the fields to change. "" for routes_url or relay_ports: the flag applies. */
  adminUpdateEntrances(req: EntranceSettingsRequest) {
    return this.call<EntranceSettings>('PATCH', '/api/v1/admin/entrances', req)
  }
  /** The update state of the relay host; 404 on a relay without an updater. */
  adminUpdate() {
    return this.call<UpdateStatus>('GET', '/api/v1/admin/update')
  }
  /** Updates the relay host. Every node and user loses the relay while it restarts. version: the newest that the caller knows. */
  upgradeRelay(version?: string) {
    return this.call<UpgradeResponse>('POST', '/api/v1/admin/upgrade', version ? { confirm: true, version } : { confirm: true })
  }
  /** The secret store of the relay: kind, health and counts. */
  adminSecrets() {
    return this.call<SecretsStoreStatus>('GET', '/api/v1/admin/secrets')
  }
  /** The stores of the relay host and if each works now (relays from 0.2.5). */
  adminSecretsStores() {
    return this.call<SecretsStores>('GET', '/api/v1/admin/secrets/stores')
  }
  /** Stores the store choice; a loaded master key moves to the new store. */
  adminSecretsUseStore(req: SecretsStoreRequest) {
    return this.call<SecretsStoreStatus>('POST', '/api/v1/admin/secrets/store', req)
  }
  /** Opens the sealed key file of the file store. 400 on a wrong passphrase, 429 after too many tries. */
  adminSecretsUnlock(passphrase: string) {
    return this.call<SecretsStoreStatus>('POST', '/api/v1/admin/secrets/unlock', { passphrase })
  }
  /** Forgets the key in memory; dens with secrets do not start until an unlock. */
  adminSecretsLock() {
    return this.call<SecretsStoreStatus>('POST', '/api/v1/admin/secrets/lock', { confirm: true })
  }
  /** Makes a new master key and encrypts every secret version again. */
  adminSecretsRotate() {
    return this.call<SecretsStoreStatus>('POST', '/api/v1/admin/secrets/rotate-key', { confirm: true })
  }
  /** The key ring sealed with a passphrase of 12 or more characters. */
  adminSecretsExport(passphrase: string) {
    return this.call<SecretsBackup>('POST', '/api/v1/admin/secrets/export', { passphrase })
  }
  /** Loads the key ring of a backup. 400 on a wrong passphrase. */
  adminSecretsImport(backup: SecretsBackup, passphrase: string) {
    return this.call<SecretsStoreStatus>('POST', '/api/v1/admin/secrets/import', { backup, passphrase })
  }
}

function teamPath(team: string) {
  return `/api/v1/teams/${seg(team)}`
}

function secretPath(team: string, name: string) {
  return `${teamPath(team)}/secrets/${seg(name)}`
}

function teamHeader(team: string) {
  return { 'X-Knoll-Team': team }
}
