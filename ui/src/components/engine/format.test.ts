import { describe, expect, it } from 'vitest'
import type { ProgressStep } from '../../api/types'
import { eta, hostChips, overallPercent, progressNumbers, resourceLimits, resourceProblem, segmentFill, segmentTip, speed } from './format'

const MB = 1_000_000

describe('engine progress format', () => {
  it('formats the numbers line while downloading', () => {
    expect(progressNumbers({ step: 'x', bytes_done: 412.4 * MB, bytes_total: 870 * MB, bytes_per_sec: 18.2 * MB, eta_sec: 25 })).toBe(
      '412 of 870 MB · 18 MB/s · 0:25 left',
    )
    expect(progressNumbers({ step: 'x', bytes_done: 10 * MB, bytes_total: 870 * MB, bytes_per_sec: 8.44 * MB, eta_sec: 3725 })).toBe(
      '10 of 870 MB · 8.4 MB/s · 1:02:05 left',
    )
  })

  it('leaves the step text out and the percent out when the step text shows', () => {
    const step = 'Step 3/12 · RUN apt-get install xfce4'
    expect(progressNumbers({ step, percent: 20, eta_sec: 200 }, false)).toBe('3:20 left')
    expect(progressNumbers({ step, percent: 20 }, false)).toBe('')
    expect(progressNumbers({ step, bytes_done: 120 * MB, bytes_total: 322 * MB, bytes_per_sec: 18 * MB }, false)).toBe('120 of 322 MB · 18 MB/s')
  })

  it('shows only the percent after the downloads', () => {
    expect(progressNumbers({ step: 'Boot', bytes_done: 870 * MB, bytes_total: 870 * MB, percent: 63.7 })).toBe('63%')
    expect(progressNumbers({ step: 'Boot' })).toBe('')
  })

  it('formats speed and ETA', () => {
    expect(speed(9.96 * MB)).toBe('10.0 MB/s')
    expect(speed(42 * MB)).toBe('42 MB/s')
    expect(eta(59)).toBe('0:59')
    expect(eta(600)).toBe('10:00')
    expect(eta(3600)).toBe('1:00:00')
  })

  it('fills segments by state and bytes', () => {
    const s = (over: Partial<ProgressStep>): ProgressStep => ({ id: 'a', label: 'Debian image', state: 'pending', weight: 30, ...over })
    expect(segmentFill(s({}))).toBe(0)
    expect(segmentFill(s({ state: 'done' }))).toBe(100)
    expect(segmentFill(s({ state: 'failed' }))).toBe(100)
    expect(segmentFill(s({ state: 'active', bytes_done: 161 * MB, bytes_total: 322 * MB }))).toBe(50)
    expect(segmentTip(s({ state: 'active', bytes_done: 120 * MB, bytes_total: 322 * MB }))).toBe('Debian image · 120 of 322 MB')
    expect(segmentTip(s({ label: 'Unpack', state: 'done' }))).toBe('Unpack · Done')
  })

  it('does not count an active step without bytes in the overall percent', () => {
    const steps: ProgressStep[] = [
      { id: 'fetch', label: 'Download', state: 'active', weight: 27 },
      { id: 'stage', label: 'Unpack', state: 'pending', weight: 13 },
    ]
    // The server leaves out a percent of 0: the start of the download is 0%, not the full weight of the step.
    expect(overallPercent({ step: 'Download', steps })).toBe(0)
    expect(overallPercent({ step: 'Download', steps: [{ ...steps[0], bytes_done: 6, bytes_total: 12 }, steps[1]] })).toBe(13.5)
    expect(overallPercent({ step: 'Unpack', steps: [{ ...steps[0], state: 'done' }, { ...steps[1], state: 'active' }] })).toBe(27)
    expect(overallPercent({ step: 'Download', percent: 25, steps })).toBe(25)
  })
})

describe('engine resources format', () => {
  it('limits the VM to the host', () => {
    const l = resourceLimits({ cpus: 4, memory_mb: 4096, disk_gb: 40 }, { cpus: 10, memory_mb: 16384, disk_free_mb: 20 * 1024 })
    expect(l).toEqual({ maxCpus: 10, maxMemoryGb: 16, minDiskGb: 10, maxDiskGb: 60 })
    expect(resourceProblem({ cpus: '4', memoryGb: '4', diskGb: '40' }, l)).toBeNull()
    expect(resourceProblem({ cpus: '11', memoryGb: '4', diskGb: '40' }, l)).toBe('This machine has 10 CPUs.')
    expect(resourceProblem({ cpus: '4', memoryGb: '0.5', diskGb: '40' }, l)).toBe('Set 1 GB of memory or more.')
    expect(resourceProblem({ cpus: '4', memoryGb: '4', diskGb: '9' }, l)).toBe('Set 10 GB of disk or more.')
    expect(resourceProblem({ cpus: '4', memoryGb: '4', diskGb: '61' }, l)).toBe('Only 60 GB of disk fit on this machine.')
  })

  it('shows host chips', () => {
    expect(hostChips({ cpus: 12, memory_mb: 15872, disk_free_mb: 894_000 }).map((c) => c.label)).toEqual(['12 CPUs', '15.5 GB', '873 GB free'])
  })
})
