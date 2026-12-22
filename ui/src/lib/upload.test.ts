import { afterEach, describe, expect, it, vi } from 'vitest'
import { setSession } from '@/api/session'
import { fileLines, humanSize, uploadFile } from './upload'

describe('uploadFile', () => {
  afterEach(() => {
    vi.restoreAllMocks()
    setSession('')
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
