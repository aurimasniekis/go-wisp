import { act, renderHook } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { MAX_FILE, MAX_SENDING } from '@/lib/upload'
import { useAttachments } from './useAttachments'

describe('useAttachments', () => {
  afterEach(() => vi.restoreAllMocks())

  it('says a file is just over the limit when its size reads the same', () => {
    const { result } = renderHook(() => useAttachments('me', 'web_chat'))
    const file = new File(['x'], 'big.bin')
    Object.defineProperty(file, 'size', { value: MAX_FILE + 1 })
    act(() => result.current.add([file]))
    expect(result.current.items[0].error).toBe('just over 20.0 MB: the most is 20.0 MB')
  })

  it('cancels the uploads of chips that go, without starting those waiting', () => {
    const send = vi.spyOn(XMLHttpRequest.prototype, 'send').mockImplementation(() => {})
    // jsdom fires no abort event for a send that is mocked away.
    vi.spyOn(XMLHttpRequest.prototype, 'abort').mockImplementation(function (this: XMLHttpRequest) {
      this.onabort?.(new ProgressEvent('abort'))
    })
    const { result, unmount } = renderHook(() => useAttachments('me', 'web_chat'))
    act(() => result.current.add(Array.from({ length: 5 }, (_, i) => new File(['x'], `${i}.txt`))))
    expect(send).toHaveBeenCalledTimes(MAX_SENDING)
    unmount()
    expect(send).toHaveBeenCalledTimes(MAX_SENDING)
  })

  it('says a file waits when the page has no place for it, and the rest are uploading', () => {
    vi.spyOn(XMLHttpRequest.prototype, 'send').mockImplementation(() => {})
    vi.spyOn(XMLHttpRequest.prototype, 'abort').mockImplementation(function (this: XMLHttpRequest) {
      this.onabort?.(new ProgressEvent('abort'))
    })
    const { result, unmount } = renderHook(() => useAttachments('me', 'web_chat'))
    act(() => result.current.add(Array.from({ length: MAX_SENDING + 2 }, (_, i) => new File(['x'], `${i}.txt`))))
    expect(result.current.items.map((p) => !!p.waiting)).toEqual([false, false, false, true, true])
    expect(result.current.uploading).toBe(true)
    unmount()
  })
})
