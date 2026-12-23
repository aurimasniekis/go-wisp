import { afterEach, describe, expect, it, vi } from 'vitest'
import { setSession } from '@/api/session'
import { fileLines, humanSize, MAX_SENDING, uploadFile } from './upload'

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
