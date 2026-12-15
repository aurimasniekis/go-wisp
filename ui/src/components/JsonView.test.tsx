import { fireEvent, render, screen } from '@testing-library/react'
import { MantineProvider } from '@mantine/core'
import { describe, expect, it } from 'vitest'
import { formatPartialJSON, JsonView, jsonSummary, parseJSON } from './JsonView'

describe('parseJSON', () => {
  it('parses objects and arrays, opens JSON inside strings, and leaves other text alone', () => {
    expect(parseJSON('{"a":1}')).toEqual({ a: 1 })
    expect(parseJSON('[{"type":"text","text":"{\\"ok\\":true}"}]')).toEqual([{ type: 'text', text: { ok: true } }])
    expect(parseJSON('done')).toBeUndefined()
    expect(parseJSON('{not json}')).toBeUndefined()
    expect(parseJSON('42')).toBeUndefined()
  })
  it('lays out JSON that was cut short', () => {
    expect(formatPartialJSON('{"a":[1,2],"b":"x, {y}","c":{"d":"lo…')).toBe('{\n  "a": [\n    1,\n    2\n  ],\n  "b": "x, {y}",\n  "c": {\n    "d": "lo…')
  })
  it('sums JSON up in a few words', () => {
    expect(jsonSummary({ a: 1, b: 2 })).toBe('{ a, b }')
    expect(jsonSummary([1, 2, 3])).toBe('[3 items]')
    expect(jsonSummary({ a: 1, b: 1, c: 1, d: 1, e: 1, f: 1, g: 1, h: 1 })).toBe('{ a, b, c, d, e, f, … 2 more }')
  })
})

describe('JsonView', () => {
  it('shows a tree that folds, and the formatted JSON', () => {
    const value = { track: { name: 'DANCE', artists: [{ name: 'Slayyyter' }] }, ok: true, n: 3 }
    render(<MantineProvider><JsonView value={value} open={1} label="Output" /></MantineProvider>)
    expect(screen.getByText('ok')).toBeInTheDocument()
    expect(screen.getByText('true')).toBeInTheDocument()
    // The second level starts folded, its keys summed up.
    expect(screen.getByText('name, artists')).toBeInTheDocument()
    expect(screen.queryByText('"DANCE"')).not.toBeInTheDocument()
    fireEvent.click(screen.getByText('track'))
    expect(screen.getByText('"DANCE"')).toBeInTheDocument()
    expect(screen.getByText('1 item')).toBeInTheDocument()
    fireEvent.click(screen.getByText('JSON'))
    expect(screen.getByLabelText('Output').textContent).toContain('"name": "DANCE"')
  })
})
