import { describe, expect, it } from 'vitest'
import { fileLines, humanSize } from './upload'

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
