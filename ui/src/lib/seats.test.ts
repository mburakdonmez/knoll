import { describe, expect, it } from 'vitest'
import type { PlanCatalog } from '../api/types'
import { effectiveSeats, freeSeatsText, limitsForSeats, monthlyTotal, seatText, usd } from './seats'

const C: PlanCatalog = {
  enabled: true,
  free_members: 2,
  free_nodes: 3,
  free_dens: 5,
  free_seats: 2,
  seat_members: 1,
  seat_nodes: 10,
  seat_dens: 100,
  seat_price_usd: 5,
  billing: true,
}

describe('seat math', () => {
  it('uses the free limits with 0 paid seats', () => {
    expect(effectiveSeats(C, 0)).toBe(0)
    expect(limitsForSeats(C, 0)).toEqual({ members: 2, nodes: 3, dens: 5 })
  })

  it('upgrades the free seats with the first purchase: S = 1 gives E = 3', () => {
    expect(effectiveSeats(C, 1)).toBe(3)
    expect(limitsForSeats(C, 1)).toEqual({ members: 3, nodes: 30, dens: 300 })
  })

  it('scales linearly after that', () => {
    expect(limitsForSeats(C, 10)).toEqual({ members: 12, nodes: 120, dens: 1200 })
    expect(limitsForSeats({ ...C, free_seats: 0 }, 1)).toEqual({ members: 1, nodes: 10, dens: 100 })
  })

  it('prices paid seats only', () => {
    expect(monthlyTotal(C, 1)).toBe(5)
    expect(monthlyTotal(C, 7)).toBe(35)
    expect(monthlyTotal({ ...C, seat_price_usd: 4.99 }, 3)).toBe(14.97)
    expect(usd(5)).toBe('$5')
    expect(usd(14.97)).toBe('$14.97')
  })

  it('explains the seat', () => {
    expect(seatText(C)).toBe('1 seat = 1 member, 10 nodes, 100 dens')
    expect(freeSeatsText(C)).toBe('your first purchase upgrades the 2 free seats too')
    expect(freeSeatsText({ ...C, free_seats: 1 })).toBe('your first purchase upgrades the 1 free seat too')
    expect(freeSeatsText({ ...C, free_seats: 0 })).toBe('')
  })
})
