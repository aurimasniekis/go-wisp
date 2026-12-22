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

/**
 * Uploads one file (POST /attachments/{operator}, multipart) with progress: fetch has no upload progress, so this is
 * an XMLHttpRequest. The promise rejects with the problem's detail when the server refuses it.
 */
export function uploadFile(operator: string, file: File, source: string, onProgress: (fraction: number) => void) {
  const xhr = new XMLHttpRequest()
  const done = new Promise<Attachment>((resolve, reject) => {
    xhr.open('POST', `${API_PREFIX}/attachments/${encodeURIComponent(operator)}?source=${encodeURIComponent(source)}`)
    // Outside the API client, so its CSRF header is set here: sign-in refuses an upload without it.
    const csrf = csrfToken()
    if (csrf) xhr.setRequestHeader(CSRF_HEADER, csrf)
    xhr.responseType = 'json'
    xhr.upload.onprogress = (e) => e.lengthComputable && onProgress(e.loaded / e.total)
    xhr.onload = () => {
      if (xhr.status === 201) return resolve(xhr.response as Attachment)
      const p = xhr.response as { detail?: string; title?: string } | null
      reject(new Error(p?.detail || p?.title || `upload failed (${xhr.status})`))
    }
    xhr.onerror = () => reject(new Error('upload failed: the server did not answer'))
    xhr.onabort = () => reject(new Error('upload cancelled'))
    const form = new FormData()
    form.append('file', file, file.name)
    xhr.send(form)
  })
  return { done, abort: () => xhr.abort() }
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
