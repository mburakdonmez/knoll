import { describe, expect, it } from 'vitest'
import { job } from '../test/helpers'
import { restartJobs, waitLeft } from './jobs'

const NOW = Date.parse('2026-01-02T12:00:00Z')
const ago = (hours: number) => new Date(NOW - hours * 3_600_000).toISOString()
const ids = (r: ReturnType<typeof restartJobs>) => ({ waits: r.waits.map((j) => j.id), stuck: r.stuck.map((j) => j.id) })

describe('restartJobs', () => {
  it('counts every active job except the update and a recording', () => {
    const jobs = [
      job({ id: 'build', created_at: ago(1) }),
      job({ id: 'future', kind: 'volume_backup' as never, created_at: ago(1) }),
      job({ id: 'update', kind: 'app_update', created_at: ago(1) }),
      job({ id: 'recording', kind: 'recording', created_at: ago(1) }),
      job({ id: 'done', state: 'done', created_at: ago(1) }),
    ]
    expect(ids(restartJobs(jobs, NOW))).toEqual({ waits: ['build', 'future'], stuck: [] })
  })

  it('stops the wait 6 hours after the start, the retry or the request', () => {
    const jobs = [
      job({ id: 'late start', created_at: ago(9), started_at: ago(1) }),
      job({ id: 'retry', state: 'queued', created_at: ago(9), queued_at: ago(1) }),
      job({ id: 'below', state: 'queued', created_at: ago(5.9) }),
      job({ id: 'limit', state: 'queued', created_at: ago(6) }),
      job({ id: 'runs', created_at: ago(9), started_at: ago(7) }),
    ]
    expect(ids(restartJobs(jobs, NOW))).toEqual({ waits: ['late start', 'retry', 'below'], stuck: ['limit', 'runs'] })
  })
})

describe('waitLeft', () => {
  it('tells the rest of the wait, and null when it is over', () => {
    const inMinutes = (m: number) => new Date(NOW + m * 60_000).toISOString()
    expect(waitLeft(undefined, NOW)).toBe('6 hours')
    expect(waitLeft(inMinutes(310), NOW)).toBe('5 hours 10 minutes')
    expect(waitLeft(inMinutes(60), NOW)).toBe('1 hour')
    expect(waitLeft(inMinutes(0.5), NOW)).toBe('1 minute')
    expect(waitLeft(inMinutes(0), NOW)).toBeNull()
    expect(waitLeft(inMinutes(-90), NOW)).toBeNull()
  })
})
