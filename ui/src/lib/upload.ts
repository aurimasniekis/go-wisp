import { API_PREFIX, CSRF_HEADER, csrfToken } from '@/api/session'
import type { Schemas } from '@/api/client'

export type Attachment = Schemas['Attachment']

/** The most one file may be (the server's attachment.MaxSize). */
export const MAX_FILE = 20 << 20
/** The most files one message carries (the server's api.MaxMessageFiles). */
export const MAX_FILES = 10

/** Where a stored file is served: images inline, anything else as a download. */
export const attachmentURL = (operator: string, id: string) => `${API_PREFIX}/attachments/${encodeURIComponent(operator)}/${encodeURIComponent(id)}`

export const isImage = (a: Pick<Attachment, 'mime'>) => ['image/jpeg', 'image/png', 'image/gif', 'image/webp'].includes(a.mime)

export function humanSize(n: number) {
  if (n >= 1 << 20) return `${(n / (1 << 20)).toFixed(1)} MB`
  if (n >= 1 << 10) return `${Math.floor(n / (1 << 10))} KB`
  return `${n} B`
}

/** The most uploads one tab sends at once: the server refuses a seventh of an account, and there may be two tabs. */
export const MAX_SENDING = 3
/**
 * How long a file the server refuses for too many uploads running is tried again, from the first refusal: ten minutes,
 * the longest an upload holds its place on the server (internal/api/uploads.go).
 */
const RETRY_FOR_MS = 10 * 60_000
/** The wait before the first retry, doubled for each one after it, and the longest wait, whatever Retry-After says. */
const FIRST_RETRY_SECONDS = 5
const MAX_RETRY_SECONDS = 60

/** Why a file is not being sent: the page has no place for it yet, or the server refused it and it is tried again. */
export type Waiting = 'turn' | 'busy'

// The uploads waiting for their turn, over every pane of the page.
const waiting: (() => void)[] = []
let sending = 0

function sendWaiting() {
  while (sending < MAX_SENDING && waiting.length > 0) {
    sending++
    waiting.shift()!()
  }
}

/** The seconds to wait before a retry: longer each time, and no less than the server's Retry-After. */
function retryWait(xhr: XMLHttpRequest, retries: number) {
  const named = Number(xhr.getResponseHeader('Retry-After'))
  return Math.min(MAX_RETRY_SECONDS, Math.max(FIRST_RETRY_SECONDS * 2 ** retries, named > 0 ? named : 0))
}

/**
 * Uploads one file (POST /attachments/{operator}, multipart) with progress: fetch has no upload progress, so this is
 * an XMLHttpRequest. It waits while MAX_SENDING others are on their way, and says so through onWaiting. A file the
 * server refuses for too many uploads running goes back to the end of the queue after a wait, for as long as
 * RETRY_FOR_MS. The promise rejects with the problem's detail when the server refuses it for good. sending says whether
 * it is on its way now.
 */
export function uploadFile(
  operator: string,
  file: File,
  source: string,
  onProgress: (fraction: number) => void,
  onWaiting: (waiting: Waiting | undefined) => void = () => {},
) {
  let xhr = new XMLHttpRequest()
  let start = () => {}
  let cancel = () => {}
  let retry: ReturnType<typeof setTimeout> | undefined
  let retries = 0
  let giveUpAt: number | undefined
  let onItsWay = false
  const done = new Promise<Attachment>((resolve, reject) => {
    const over = () => {
      onItsWay = false
      sending--
      sendWaiting()
    }
    const again = (seconds: number) => {
      onWaiting('busy')
      retry = setTimeout(() => {
        retry = undefined
        waiting.push(start)
        sendWaiting()
      }, seconds * 1000)
    }
    start = () => {
      onItsWay = true
      onWaiting(undefined)
      onProgress(0)
      xhr = new XMLHttpRequest()
      xhr.open('POST', `${API_PREFIX}/attachments/${encodeURIComponent(operator)}?source=${encodeURIComponent(source)}`)
      // Outside the API client, so its CSRF header is set here: sign-in refuses an upload without it.
      const csrf = csrfToken()
      if (csrf) xhr.setRequestHeader(CSRF_HEADER, csrf)
      xhr.responseType = 'json'
      xhr.upload.onprogress = (e) => e.lengthComputable && onProgress(e.loaded / e.total)
      xhr.onload = () => {
        over()
        if (xhr.status === 201) return resolve(xhr.response as Attachment)
        if (xhr.status === 429) {
          const wait = retryWait(xhr, retries++)
          giveUpAt ??= Date.now() + RETRY_FOR_MS
          if (Date.now() + wait * 1000 <= giveUpAt) return again(wait)
        }
        const p = xhr.response as { detail?: string; title?: string } | null
        reject(new Error(p?.detail || p?.title || `upload failed (${xhr.status})`))
      }
      xhr.onerror = () => {
        over()
        reject(new Error('upload failed: the server did not answer'))
      }
      xhr.onabort = () => {
        over()
        reject(new Error('upload cancelled'))
      }
      const form = new FormData()
      form.append('file', file, file.name)
      xhr.send(form)
    }
    cancel = () => {
      if (retry !== undefined) {
        clearTimeout(retry)
        retry = undefined
        return reject(new Error('upload cancelled'))
      }
      const i = waiting.indexOf(start)
      if (i < 0) return xhr.abort()
      waiting.splice(i, 1)
      reject(new Error('upload cancelled'))
    }
  })
  if (sending >= MAX_SENDING) onWaiting('turn')
  waiting.push(start)
  sendWaiting()
  return { done, abort: () => cancel(), sending: () => onItsWay }
}

/** The file lines a message's text carries, as the Front sees them: [photo f-…: name, 120 KB]. */
export const FILE_LINE = /^\[(photo|document|audio|video|animation) (f-[a-z0-9]+): (.+), ([0-9.]+ (?:B|KB|MB))\]$/

/** A message's text split into its words and the files its lines name. */
export function fileLines(text: string): { text: string; files: Pick<Attachment, 'id' | 'kind' | 'name'>[] } {
  const files: Pick<Attachment, 'id' | 'kind' | 'name'>[] = []
  const rest = text.split('\n').filter((l) => {
    const m = FILE_LINE.exec(l.trim())
    if (!m) return true
    files.push({ kind: m[1], id: m[2], name: m[3] })
    return false
  })
  return { text: rest.join('\n').trim(), files }
}
