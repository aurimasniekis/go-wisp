import { useCallback, useEffect, useRef, useState } from 'react'
import { MAX_FILE, MAX_FILES, humanSize, uploadFile, type Attachment, type Waiting } from '@/lib/upload'

/** A file picked for the next message: uploading, uploaded, or refused. */
export interface Pending {
  key: string
  name: string
  size: number
  /** A local preview of an image, until the page forgets it. */
  preview?: string
  progress: number
  /** Queued behind the uploads on their way, or refused and waiting to try again: no bytes are being sent. */
  waiting?: Waiting
  att?: Attachment
  error?: string
}

/**
 * The files picked for the next message (paperclip, drop or paste): each shows as a chip and uploads as soon as the
 * page has a place for it; the message is sent with the uploaded ids. Removing a chip cancels its upload.
 */
export function useAttachments(operator: string | null, source: string) {
  const [items, setItems] = useState<Pending[]>([])
  const running = useRef(new Map<string, ReturnType<typeof uploadFile>>())
  const n = useRef(0)

  const update = (key: string, f: (p: Pending) => Pending) => setItems((all) => all.map((p) => (p.key === key ? f(p) : p)))

  // How many chips there are, for the room left: read when files are added, outside a state update (an update runs
  // twice in strict mode, and an upload must start once).
  const count = useRef(0)
  count.current = items.length

  const add = useCallback((files: Iterable<File>) => {
    if (!operator) return
    const next: Pending[] = []
    for (const f of files) {
      const key = `u${++n.current}`
      const preview = f.type.startsWith('image/') && typeof URL.createObjectURL === 'function' ? URL.createObjectURL(f) : undefined
      const p: Pending = { key, name: f.name || 'file', size: f.size, preview, progress: 0 }
      if (count.current + next.length >= MAX_FILES) {
        next.push({ ...p, error: `at most ${MAX_FILES} files in one message` })
        continue
      }
      if (f.size > MAX_FILE) {
        const size = humanSize(f.size), most = humanSize(MAX_FILE)
        next.push({ ...p, error: `${size === most ? `just over ${most}` : size}: the most is ${most}` })
        continue
      }
      const up = uploadFile(
        operator,
        f,
        source,
        (progress) => update(key, (q) => ({ ...q, progress })),
        (waiting) => {
          // Said before the chip is in the list when the upload waits from the start, so it is set on the chip itself.
          p.waiting = waiting
          update(key, (q) => ({ ...q, waiting }))
        },
      )
      running.current.set(key, up)
      up.done.then(
        (att) => update(key, (q) => ({ ...q, att, progress: 1, waiting: undefined })),
        (err: Error) => update(key, (q) => ({ ...q, error: err.message, waiting: undefined })),
      ).finally(() => running.current.delete(key))
      next.push(p)
    }
    count.current += next.length
    setItems((all) => [...all, ...next])
  }, [operator, source])

  const remove = useCallback((key: string) => {
    running.current.get(key)?.abort()
    setItems((all) => {
      const p = all.find((q) => q.key === key)
      if (p?.preview) URL.revokeObjectURL(p.preview)
      return all.filter((q) => q.key !== key)
    })
  }, [])

  /** Forgets the chips once their message is sent (the previews go with them). */
  const clear = useCallback(() => {
    // An upload whose chip goes would hold up the ones behind it.
    // The waiting first: ending one that is on its way starts the next one waiting. A file tried again is queued behind
    // files picked after it, so the order they were picked in doesn't tell.
    const ups = [...running.current.values()]
    ;[...ups.filter((u) => !u.sending()), ...ups.filter((u) => u.sending())].forEach((u) => u.abort())
    setItems((all) => {
      all.forEach((p) => p.preview && URL.revokeObjectURL(p.preview))
      return []
    })
  }, [])

  // Another operator or source starts empty.
  useEffect(() => clear, [operator, source, clear])

  const ids = items.flatMap((p) => (p.att ? [p.att.id] : []))
  const uploading = items.some((p) => !p.att && !p.error)
  return { items, add, remove, clear, ids, uploading }
}

/** The files a paste carries (a screenshot, files copied in the file manager); none for plain text. */
export function pastedFiles(e: React.ClipboardEvent): File[] {
  return [...(e.clipboardData?.files ?? [])]
}
