import { describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen, within } from '@testing-library/react'
import type { HistoryQuery } from '../../api/metrics'
import type { MetricHistory } from '../../api/types'
import { cores, niceMax, rangeQuery, rate, RANGES, segments, size } from '../../lib/metrics'
import { denUsage as usage } from '../../test/helpers'
import { MetricChart } from './MetricChart'
import { RangePicker } from './RangePicker'
import { UsageHistory } from './UsageHistory'
import { UsageTiles } from './UsageTiles'

const tile = (name: string) => within(screen.getByRole('listitem', { name }))

describe('formatters', () => {
  it('formats bytes, rates and cores', () => {
    expect(size(512)).toBe('512 B')
    expect(size(3.2 * 1024 * 1024)).toBe('3.2 MB')
    expect(size(1536 * 1024 * 1024)).toBe('1.5 GB')
    expect(rate(30 * 1024)).toBe('30 KB/s')
    expect(cores(1)).toBe('1 core')
    expect(cores(0.254)).toBe('0.25 cores')
    expect(niceMax(0.63)).toBe(1)
    expect(niceMax(600 * 1024 * 1024, true)).toBe(1000 * 1024 * 1024)
    expect(segments([0, 10_000, 20_000, 60_000, 70_000], 10)).toEqual([
      [0, 2],
      [3, 4],
    ])
  })
})

/** The text of a tile without its tooltips: what the tile shows before a hover. */
const body = (name: string) => {
  const li = screen.getByRole('listitem', { name }).cloneNode(true) as HTMLElement
  li.querySelectorAll('[role="tooltip"]').forEach((t) => t.remove())
  return li.textContent
}
/** The tooltip of the tile itself (not of its note). */
const tileTip = (name: string) => screen.getByRole('listitem', { name }).querySelector('.usage-tile-tip > [role="tooltip"]')?.textContent

describe('UsageTiles', () => {
  it('shows the value and a short token, the details only in the tooltip', () => {
    render(<UsageTiles usage={usage()} />)
    expect(body('CPU')).toBe('CPU0.5 cores50%')
    expect(tileTip('CPU')).toBe('50% of 1 core (limit)')
    expect(body('Memory')).toBe('Memory256 MB50%')
    expect(tileTip('Memory')).toBe('50% of 512 MB')
    expect(body('Disk')).toBe('Disk103 MB')
    expect(tileTip('Disk')).toMatch(/^Changes .* · home .* · image /)
    expect(body('Network in/out')).toBe('Network in/out↓ 1.5 MB/s↑ 30 KB/s')
    expect(tileTip('Network in/out')).toMatch(/^Now: 1.5 MB\/s in, 30 KB\/s out\nSince start: .* in, .* out$/)
    expect(body('Block IO')).toBe('Block IOR 0 B/sW 2 MB/s')
    expect(tileTip('Block IO')).toMatch(/^Now: 0 B\/s read, 2 MB\/s written\nSince start: .* read, .* written$/)
    expect(body('PIDs')).toBe('PIDs41')
    expect(tileTip('PIDs')).toBeUndefined()
  })

  it('puts a note into the tooltip of an info icon beside the label, and shows "—" for a missing metric', () => {
    render(
      <UsageTiles
        usage={usage({
          notes: [
            { metric: 'pids', missing: true, text: 'gVisor hides the processes from the engine.' },
            { metric: 'memory', text: 'Includes the files in /tmp.' },
          ],
        })}
      />,
    )
    expect(body('PIDs')).toBe('PIDsNote—')
    expect(tile('PIDs').queryByText('41')).toBeNull()
    expect(screen.getByRole('listitem', { name: 'PIDs' }).querySelector('.usage-tile-note [role="tooltip"]')?.textContent).toBe(
      'gVisor hides the processes from the engine.',
    )
    expect(body('Memory')).toBe('MemoryNote256 MB50%')
    expect(body('Memory')).not.toContain('/tmp')
    const note = screen.getByRole('listitem', { name: 'Memory' }).querySelector('.usage-tile-note') as HTMLElement
    expect(note.tabIndex).toBe(0)
    expect(within(note).getByRole('tooltip').textContent).toBe('Includes the files in /tmp.')
    expect(tileTip('Memory')).toBe('50% of 512 MB')
    expect(tile('CPU').queryByText('Note')).toBeNull()
  })
})

describe('MetricChart', () => {
  const t0 = Date.parse('2026-11-02T10:00:00Z')
  // 10 s steps with a gap between the third and the fourth point.
  const times = [0, 10, 20, 60, 70].map((s) => t0 + s * 1000)
  const chart = (limit?: number) =>
    render(
      <MetricChart
        title="Network"
        times={times}
        step={10}
        from={t0}
        to={t0 + 70_000}
        format={rate}
        bytes
        limit={limit ? { value: limit, label: 'Limit' } : undefined}
        series={[
          { label: 'In', values: [1024, 2048, 4096, 1024, 0] },
          { label: 'Out', values: [0, 0, 512, 512, 512] },
        ]}
      />,
    )

  it('draws one path per series and run, with a gap for the missing steps', () => {
    const { container } = chart()
    const lines = container.querySelectorAll('path.metric-line')
    // Two series × two runs.
    expect(lines).toHaveLength(4)
    expect([...lines].filter((l) => l.getAttribute('data-series') === 'In')).toHaveLength(2)
    expect(screen.queryByTestId('limit-line')).toBeNull()
    expect(screen.getByRole('img').getAttribute('aria-label')).toBe('Network, last value: In 0 B/s, Out 512 B/s')
  })

  it('draws the limit as a dashed line', () => {
    chart(8192)
    expect(screen.getByTestId('limit-line')).toBeTruthy()
    expect(screen.getByText('Limit 8 KB/s')).toBeTruthy()
  })

  it('shows the time and the values of the hovered step', () => {
    chart()
    const svg = screen.getByRole('img')
    // The default width is 640 px; the plot starts at 64 px and is 566 px wide. 20 s of 70 s is the third point.
    fireEvent.mouseMove(svg, { clientX: 64 + (566 * 20) / 70 })
    const tip = screen.getByRole('status')
    expect(tip.textContent).toContain('In: 4 KB/s')
    expect(tip.textContent).toContain('Out: 512 B/s')
    fireEvent.mouseLeave(svg)
    expect(screen.queryByRole('status')).toBeNull()
  })

  it.each(['metaKey', 'ctrlKey', 'altKey', 'shiftKey'].flatMap((modifier) => ['ArrowLeft', 'ArrowRight', 'Escape'].map((key) => [modifier, key])))(
    'leaves %s + %s to the browser and keeps the marker',
    (modifier, key) => {
      chart()
      const svg = screen.getByRole('img')
      fireEvent.mouseMove(svg, { clientX: 64 + (566 * 20) / 70 })
      const before = screen.getByRole('status').textContent
      // fireEvent returns false after preventDefault.
      expect.soft(fireEvent.keyDown(svg, { key, [modifier]: true })).toBe(true)
      expect(screen.queryByRole('status')?.textContent).toBe(before)
    },
  )

  it('moves the marker with the arrow keys, stops at the ends and hides it with Escape', () => {
    chart()
    const svg = screen.getByRole('img')
    const steps: [string, string, string][] = [
      ['ArrowLeft', 'In: 1 KB/s', 'Out: 512 B/s'],
      ['ArrowRight', 'In: 0 B/s', 'Out: 512 B/s'],
      ['ArrowRight', 'In: 0 B/s', 'Out: 512 B/s'],
      ['ArrowLeft', 'In: 1 KB/s', 'Out: 512 B/s'],
      ['ArrowLeft', 'In: 4 KB/s', 'Out: 512 B/s'],
      ['ArrowLeft', 'In: 2 KB/s', 'Out: 0 B/s'],
      ['ArrowLeft', 'In: 1 KB/s', 'Out: 0 B/s'],
      ['ArrowLeft', 'In: 1 KB/s', 'Out: 0 B/s'],
    ]
    for (const [key, input, output] of steps) {
      expect(fireEvent.keyDown(svg, { key })).toBe(false)
      const tip = screen.getByRole('status')
      expect(tip.textContent).toContain(input)
      expect(tip.textContent).toContain(output)
    }
    expect(fireEvent.keyDown(svg, { key: 'Escape' })).toBe(false)
    expect(screen.queryByRole('status')).toBeNull()
  })

  it('says when the range has no data', () => {
    render(<MetricChart title="CPU" times={[]} step={10} from={t0} to={t0 + 3_600_000} format={cores} series={[{ label: 'CPU', values: [] }]} />)
    expect(screen.getByText('No data for this range.')).toBeTruthy()
  })
})

describe('RangePicker', () => {
  it('offers the five ranges', () => {
    const onChange = vi.fn()
    render(<RangePicker value="1h" onChange={onChange} />)
    expect(screen.getAllByRole('radio').map((r) => r.textContent)).toEqual(['1 h', '24 h', '7 d', '30 d', '1 y'])
    fireEvent.click(screen.getByRole('radio', { name: '30 d' }))
    expect(onChange).toHaveBeenCalledWith('30d')
  })

  it('asks for the step of the chosen range', async () => {
    const empty: MetricHistory = { node_id: 'n1', from: '2026-11-02T09:00:00Z', to: '2026-11-02T10:00:00Z', step: 10, cpu_limit: 0, memory_limit: 0, points: [] }
    const load = vi.fn<(q: HistoryQuery, signal: AbortSignal) => Promise<MetricHistory>>(async () => empty)
    render(<UsageHistory load={load} pollKey="t" charts={() => []} />)
    expect(load.mock.calls[0][0]).toMatchObject({ step: 10 })
    for (const [label, step] of [
      ['24 h', 300],
      ['7 d', 1800],
      ['30 d', 7200],
      ['1 y', 86_400],
    ] as const) {
      fireEvent.click(screen.getByRole('radio', { name: label }))
      await vi.waitFor(() => expect(load.mock.lastCall?.[0]).toMatchObject({ step }))
      const q = load.mock.lastCall![0]
      expect(q.to - q.from).toBe(RANGES.find((r) => r.label === label)!.seconds)
    }
    expect(rangeQuery(RANGES[0], 3_600_000)).toEqual({ from: 0, to: 3600, step: 10 })
  })
})
