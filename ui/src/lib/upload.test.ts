import { afterEach, describe, expect, it, vi } from 'vitest'
import { setSession } from '@/api/session'
import { fileLines, humanSize, MAX_RETRIES, MAX_SENDING, uploadFile } from './upload'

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
      const waits: boolean[] = []
      const up = uploadFile('me', new File(['x'], 'a.txt'), 'web_chat', () => {}, (w) => waits.push(w))
      const end = up.done.then(() => 'sent', (e: Error) => e.message)
      answer(sent[0], 429, { 'Retry-After': '5' })
      expect(sent).toHaveLength(1)
      expect(waits).toEqual([false, true])
      vi.advanceTimersByTime(4999)
      expect(sent).toHaveLength(1)
      vi.advanceTimersByTime(1)
      expect(sent).toHaveLength(2)
      expect(waits).toEqual([false, true, false])
      answer(sent[1], 201)
      await expect(end).resolves.toBe('sent')
    } finally {
      vi.useRealTimers()
    }
  })

  it('uses the default wait when the server names no Retry-After', () => {
    vi.useFakeTimers()
    try {
      const sent: XMLHttpRequest[] = []
      vi.spyOn(XMLHttpRequest.prototype, 'send').mockImplementation(function (this: XMLHttpRequest) {
        sent.push(this)
      })
      uploadFile('me', new File(['x'], 'a.txt'), 'web_chat', () => {})
      answer(sent[0], 429)
      vi.advanceTimersByTime(5000)
      expect(sent).toHaveLength(2)
      answer(sent[1], 201)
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

  it('gives up after MAX_RETRIES tries, with the words the server answered', async () => {
    vi.useFakeTimers()
    try {
      const sent: XMLHttpRequest[] = []
      vi.spyOn(XMLHttpRequest.prototype, 'send').mockImplementation(function (this: XMLHttpRequest) {
        sent.push(this)
      })
      const refused = { detail: 'too many uploads are running: try again when one has finished' }
      const up = uploadFile('me', new File(['x'], 'a.txt'), 'web_chat', () => {})
      const end = up.done.then(() => 'sent', (e: Error) => e.message)
      for (let i = 0; i < MAX_RETRIES; i++) {
        answer(sent[i], 429, { 'Retry-After': '1' }, refused)
        vi.advanceTimersByTime(1000)
      }
      expect(sent).toHaveLength(MAX_RETRIES + 1)
      answer(sent[MAX_RETRIES], 429, { 'Retry-After': '1' }, refused)
      await expect(end).resolves.toBe(refused.detail)
      expect(sent).toHaveLength(MAX_RETRIES + 1)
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
