// Plan math of docs/ARCHITECTURE.md "Plans": with S paid seats the team has
// E = S + free seats, and its limits are E × the seat limits. With 0 paid
// seats the free limits apply.

import type { PlanCatalog, RelayInfo, Team } from '../api/types'
import { count } from './format'

/**
 * Plans are on for the team. With plans off the relay gives every team the
 * "unlimited" plan: the UI then shows no plan, seat, limit or billing text.
 */
export function plansOn(team: Pick<Team, 'plan'> | undefined): boolean {
  const name = team?.plan?.name
  return !!name && name !== 'unlimited'
}

/** Plans are on for the relay. */
export function relayPlansOn(info: Pick<RelayInfo, 'plans'> | undefined): boolean {
  return !!info?.plans?.enabled
}

export interface Limits {
  members: number
  nodes: number
  dens: number
}

export function freeLimits(c: PlanCatalog): Limits {
  return { members: c.free_members, nodes: c.free_nodes, dens: c.free_dens }
}

/** Effective seats for a number of paid seats: 0 when nothing is paid. */
export function effectiveSeats(c: PlanCatalog, paidSeats: number): number {
  return paidSeats > 0 ? paidSeats + c.free_seats : 0
}

export function limitsForSeats(c: PlanCatalog, paidSeats: number): Limits {
  const e = effectiveSeats(c, paidSeats)
  if (e === 0) return freeLimits(c)
  return { members: e * c.seat_members, nodes: e * c.seat_nodes, dens: e * c.seat_dens }
}

export function monthlyTotal(c: PlanCatalog, paidSeats: number): number {
  return Math.round(paidSeats * c.seat_price_usd * 100) / 100
}

export function usd(n: number): string {
  return Number.isInteger(n) ? `$${n}` : `$${n.toFixed(2)}`
}

export function limitsText(l: Limits): string {
  return `${count(l.members, 'member', 'members')}, ${count(l.nodes, 'node', 'nodes')}, ${count(l.dens, 'den', 'dens')}`
}

/** "1 seat = 1 member, 10 nodes, 100 dens" */
export function seatText(c: PlanCatalog): string {
  return `1 seat = ${limitsText({ members: c.seat_members, nodes: c.seat_nodes, dens: c.seat_dens })}`
}

/** "your first purchase upgrades the 2 free seats too" (empty when there are no free seats). */
export function freeSeatsText(c: PlanCatalog): string {
  if (c.free_seats <= 0) return ''
  return `your first purchase upgrades the ${count(c.free_seats, 'free seat', 'free seats')} too`
}
