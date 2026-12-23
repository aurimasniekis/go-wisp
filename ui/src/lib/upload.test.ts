import { afterEach, describe, expect, it, vi } from 'vitest'
import { setSession } from '@/api/session'
import { fileLines, humanSize, MAX_SENDING, uploadFile } from './upload'

/** Answers an upload as the server would: its status, headers and body, then the load event. */
function answer(xhr: XMLHttpRequest, status: number, headers: Record<string, string> = {}, body: unknown = null) {
  Object.defineProperty(xhr, 'status', { value: status, configurable: true })
  Object.defineProperty(xhr, 'response', { value: body, configurable: true })
  vi.spyOn(xhr, 'getResponseHeader').mockImplementation((name) => headers[name] ?? null)
  xhr.onload?.(new ProgressEvent('load'))
}

describe('uploadFile', () => {
  afterEach(() => {
    vi.restoreAllMocks()
    setSession('')
  })

  it('sends ten files a few at a time, each as one before it ends', async () => {
    const sent: XMLHttpRequest[] = []
    vi.spyOn(XMLHttpRequest.prototype, 'send').mockImplementation(function (this: XMLHttpRequest) {
      sent.push(this)
    })
    const ups = Array.from({ length: 10 }, (_, i) => uploadFile('me', new File(['x'], `${i}.txt`), 'web_chat', () => {}))
    const ends = ups.map((u) => u.done.then(() => 'sent', (e: Error) => e.message))
    expect(sent).toHaveLength(MAX_SENDING)
    // One removed while it waits is never sent; one removed on its way, or ending in any way, lets the next start.
    ups[9].abort()
    await expect(ends[9]).resolves.toBe('upload cancelled')
    expect(sent).toHaveLength(MAX_SENDING)
    for (let i = 0; i < 9; i++) {
      const xhr = sent[i]
      const how = [() => xhr.onload?.(new ProgressEvent('load')), () => xhr.onerror?.(new ProgressEvent('error')), () => xhr.onabort?.(new ProgressEvent('abort'))]
      how[i % 3]()
      expect(sent).toHaveLength(Math.min(9, MAX_SENDING + i + 1))
    }
    await Promise.all(ends)
  })

  it('puts a file the server refuses for too many uploads back at the end of the queue after Retry-After', async () => {
    vi.useFakeTimers()
    try {
      const sent: XMLHttpRequest[] = []
      vi.spyOn(XMLHttpRequest.prototype, 'send').mockImplementation(function (this: XMLHttpRequest) {
        sent.push(this)
      })
      const waits: unknown[] = []
      const progress: number[] = []
      const up = uploadFile('me', new File(['x'], 'a.txt'), 'web_chat', (p) => progress.push(p), (w) => waits.push(w))
      const end = up.done.then(() => 'sent', (e: Error) => e.message)
      sent[0].upload.onprogress?.call(sent[0], new ProgressEvent('progress', { lengthComputable: true, loaded: 1, total: 1 }))
      answer(sent[0], 429, { 'Retry-After': '5' })
      expect(sent).toHaveLength(1)
      expect(waits).toEqual([undefined, 'busy'])
      vi.advanceTimersByTime(4999)
      expect(sent).toHaveLength(1)
      vi.advanceTimersByTime(1)
      expect(sent).toHaveLength(2)
      expect(waits).toEqual([undefined, 'busy', undefined])
      // The retry starts its bar anew.
      expect(progress).toEqual([0, 1, 0])
      answer(sent[1], 201)
      await expect(end).resolves.toBe('sent')
    } finally {
      vi.useRealTimers()
    }
  })

  it.each([
    { name: 'no Retry-After: longer each time, up to a minute', header: undefined, want: [5, 10, 20, 40, 60, 60] },
    { name: 'a date for a Retry-After is as none', header: 'Wed, 21 Oct 2026 07:28:00 GMT', want: [5, 10, 20] },
    { name: 'never less than Retry-After', header: '30', want: [30, 30, 30, 40, 60] },
    { name: 'a Retry-After over a minute counts as one', header: '3000000', want: [60, 60] },
  ])('waits before a retry: $name', ({ header, want }) => {
    vi.useFakeTimers()
    try {
      const sent: XMLHttpRequest[] = []
      vi.spyOn(XMLHttpRequest.prototype, 'send').mockImplementation(function (this: XMLHttpRequest) {
        sent.push(this)
      })
      const up = uploadFile('me', new File(['x'], 'a.txt'), 'web_chat', () => {})
      up.done.catch(() => {})
      want.forEach((seconds, i) => {
        answer(sent[i], 429, header === undefined ? {} : { 'Retry-After': header })
        vi.advanceTimersByTime(seconds * 1000 - 1)
        expect(sent).toHaveLength(i + 1)
        vi.advanceTimersByTime(1)
        expect(sent).toHaveLength(i + 2)
      })
      answer(sent[want.length], 201)
    } finally {
      vi.useRealTimers()
    }
  })

  it('ends a file waiting to try again when it is removed, and never sends it', async () => {
    vi.useFakeTimers()
    try {
      const sent: XMLHttpRequest[] = []
      vi.spyOn(XMLHttpRequest.prototype, 'send').mockImplementation(function (this: XMLHttpRequest) {
        sent.push(this)
      })
      const up = uploadFile('me', new File(['x'], 'a.txt'), 'web_chat', () => {})
      const end = up.done.then(() => 'sent', (e: Error) => e.message)
      answer(sent[0], 429, { 'Retry-After': '2' })
      up.abort()
      await expect(end).resolves.toBe('upload cancelled')
      vi.advanceTimersByTime(10_000)
      expect(sent).toHaveLength(1)
    } finally {
      vi.useRealTimers()
    }
  })

  it('gives up ten minutes after the first refusal, with the words the server answered', async () => {
    vi.useFakeTimers()
    try {
      const sent: XMLHttpRequest[] = []
      vi.spyOn(XMLHttpRequest.prototype, 'send').mockImplementation(function (this: XMLHttpRequest) {
        sent.push(this)
      })
      const refused = { detail: 'too many uploads are running: try again when one has finished' }
      const up = uploadFile('me', new File(['x'], 'a.txt'), 'web_chat', () => {})
      let message: string | undefined
      const end = up.done.catch((e: Error) => (message = e.message))
      // Waits of 5, 10, 20, 40 and eight of 60 seconds end 555 seconds in; one more would pass ten minutes.
      const waits = [5, 10, 20, 40, ...Array<number>(8).fill(60)]
      waits.forEach((seconds, i) => {
        answer(sent[i], 429, { 'Retry-After': '5' }, refused)
        vi.advanceTimersByTime(seconds * 1000)
      })
      expect(sent).toHaveLength(waits.length + 1)
      expect(message).toBeUndefined()
      answer(sent[waits.length], 429, { 'Retry-After': '5' }, refused)
      await end
      expect(message).toBe(refused.detail)
      vi.advanceTimersByTime(600_000)
      expect(sent).toHaveLength(waits.length + 1)
    } finally {
      vi.useRealTimers()
    }
  })

  it("sends the session's CSRF token, as it is when the upload starts", () => {
    const header = vi.spyOn(XMLHttpRequest.prototype, 'setRequestHeader')
    vi.spyOn(XMLHttpRequest.prototype, 'send').mockImplementation(() => {})
    for (const token of ['csrf-1', 'csrf-2']) {
      setSession(token)
      uploadFile('me', new File(['x'], 'x.txt'), 'web_chat', () => {})
      expect(header).toHaveBeenLastCalledWith('X-CSRF-Token', token)
    }
  })
})

describe('fileLines', () => {
  it('takes the file lines out of a message', () => {
    expect(fileLines('what is this?\n[photo f-01abc: shot.png, 120 KB]\n[document f-02def: report, final.pdf, 1.2 MB]')).toEqual({
      text: 'what is this?',
      files: [{ kind: 'photo', id: 'f-01abc', name: 'shot.png' }, { kind: 'document', id: 'f-02def', name: 'report, final.pdf' }],
    })
    expect(fileLines('[photo is lovely]')).toEqual({ text: '[photo is lovely]', files: [] })
  })

  it('renders sizes as the server does', () => {
    expect([humanSize(12), humanSize(2048), humanSize(3 << 20)]).toEqual(['12 B', '2 KB', '3.0 MB'])
  })
})
