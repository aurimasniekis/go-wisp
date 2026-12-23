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
    expect(result.current.items.map((p) => p.waiting)).toEqual([undefined, undefined, undefined, 'turn', 'turn'])
    expect(result.current.uploading).toBe(true)
    unmount()
  })

  it('cancels a file queued for a retry before those on their way, so none is sent again', () => {
    vi.useFakeTimers()
    try {
      const sent: XMLHttpRequest[] = []
      vi.spyOn(XMLHttpRequest.prototype, 'send').mockImplementation(function (this: XMLHttpRequest) {
        sent.push(this)
      })
      vi.spyOn(XMLHttpRequest.prototype, 'abort').mockImplementation(function (this: XMLHttpRequest) {
        this.onabort?.(new ProgressEvent('abort'))
      })
      const { result, unmount } = renderHook(() => useAttachments('me', 'web_chat'))
      act(() => result.current.add(Array.from({ length: MAX_SENDING + 1 }, (_, i) => new File(['x'], `${i}.txt`))))
      // The first is refused: the last starts, and after its wait the first is queued behind it.
      Object.defineProperty(sent[0], 'status', { value: 429 })
      act(() => sent[0].onload?.(new ProgressEvent('load')))
      expect(result.current.items[0].waiting).toBe('busy')
      act(() => vi.advanceTimersByTime(5000))
      expect(result.current.items[0].waiting).toBe('busy')
      expect(sent).toHaveLength(MAX_SENDING + 1)
      unmount()
      expect(sent).toHaveLength(MAX_SENDING + 1)
    } finally {
      vi.useRealTimers()
    }
  })
})
