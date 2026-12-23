import { ActionIcon, Anchor, Box, Button, CloseButton, FileButton, Group, Loader, Modal, Progress, Text, Tooltip } from '@mantine/core'
import { IconDownload, IconFile, IconFileMusic, IconFileText, IconMovie, IconPaperclip, IconPhoto } from '@tabler/icons-react'
import { useState } from 'react'
import { attachmentURL, humanSize, isImage, MAX_FILES, type Attachment } from '@/lib/upload'
import classes from './Files.module.css'
import type { Pending } from './useAttachments'

export { classes as filesClasses }

/** The paperclip: picks files for the next message. */
export function AttachButton({ onFiles, disabled, label = 'Attach files' }: { onFiles: (f: File[]) => void; disabled?: boolean; label?: string }) {
  return (
    <FileButton onChange={(f) => f.length && onFiles(f)} multiple disabled={disabled}>
      {(props) => (
        <Tooltip label={`${label} (or drop or paste them; up to ${MAX_FILES})`}>
          <ActionIcon {...props} variant="subtle" size="lg" aria-label={label} disabled={disabled}><IconPaperclip size={16} /></ActionIcon>
        </Tooltip>
      )}
    </FileButton>
  )
}

/** The files picked for the next message, with their upload progress or why they were refused. */
export function PendingChips({ items, onRemove }: { items: Pending[]; onRemove: (key: string) => void }) {
  if (items.length === 0) return null
  return (
    <div className={classes.chips} aria-label="Files to send">
      {items.map((p) => (
        <div key={p.key} className={classes.chip} title={p.error ?? p.name}>
          {p.preview ? <img src={p.preview} alt="" className={classes.chipThumb} /> : <IconFile size={18} />}
          <Box style={{ minWidth: 0, flex: 1 }}>
            <Text size="xs" truncate>{p.name}</Text>
            {p.error ? (
              <Text size="xs" c="urgent.5" lineClamp={2}>{p.error}</Text>
            ) : p.att ? (
              <Text size="xs" c="dimmed">{humanSize(p.att.size)}</Text>
            ) : p.waiting ? (
              <Text size="xs" c="dimmed">{p.waiting === 'busy' ? 'The server is busy, trying again' : 'Waiting its turn'}</Text>
            ) : (
              <Group gap={4} wrap="nowrap">
                <Progress value={p.progress * 100} size="xs" style={{ flex: 1 }} aria-label={`Uploading ${p.name}`} />
                <Loader size={10} />
              </Group>
            )}
          </Box>
          <CloseButton size="xs" aria-label={`Remove ${p.name}`} onClick={() => onRemove(p.key)} />
        </div>
      ))}
    </div>
  )
}

const KIND_ICON = { photo: IconPhoto, audio: IconFileMusic, video: IconMovie, document: IconFileText, animation: IconMovie } as const

type FileRef = Pick<Attachment, 'id' | 'kind' | 'name'> & Partial<Pick<Attachment, 'mime' | 'size'>>

/**
 * A message's files: images as thumbnails that open full size, anything else as a row with a download link. Without
 * the type (a file named in a message's text) a photo is taken to be an image.
 */
export function MessageFiles({ operator, files }: { operator: string; files: FileRef[] | null | undefined }) {
  const [open, setOpen] = useState<FileRef | null>(null)
  if (!files?.length) return null
  const image = (f: FileRef) => (f.mime ? isImage({ mime: f.mime }) : f.kind === 'photo')
  return (
    <>
      <div className={classes.files}>
        {files.map((f) => {
          const url = attachmentURL(operator, f.id)
          if (image(f)) {
            return (
              <button key={f.id} type="button" onClick={() => setOpen(f)} aria-label={`Open ${f.name}`} style={{ padding: 0, border: 0, background: 'none' }}>
                <img src={url} alt={f.name} className={classes.thumb} loading="lazy" />
              </button>
            )
          }
          const Icon = KIND_ICON[f.kind as keyof typeof KIND_ICON] ?? IconFile
          return (
            <div key={f.id} className={classes.file}>
              <Icon size={18} />
              <Box style={{ minWidth: 0 }}>
                <Anchor href={url} download={f.name} size="xs" truncate display="block">{f.name}</Anchor>
                {f.size !== undefined && <Text size="xs" c="dimmed">{humanSize(f.size)}</Text>}
              </Box>
            </div>
          )
        })}
      </div>
      <Modal opened={!!open} onClose={() => setOpen(null)} title={open?.name} size="xl" lockScroll={false} centered>
        {open && (
          <>
            <img src={attachmentURL(operator, open.id)} alt={open.name} className={classes.full} />
            <Group justify="flex-end" mt="sm">
              <Button component="a" href={attachmentURL(operator, open.id)} download={open.name} variant="light" leftSection={<IconDownload size={14} />}>Download</Button>
            </Group>
          </>
        )}
      </Modal>
    </>
  )
}

/** Drop-zone handlers for a pane: files dropped on it are picked, and it is outlined while they are dragged over. */
export function useDrop(onFiles: (f: File[]) => void, enabled = true) {
  const [over, setOver] = useState(false)
  const has = (e: React.DragEvent) => enabled && [...(e.dataTransfer?.types ?? [])].includes('Files')
  return {
    over,
    props: {
      onDragOver: (e: React.DragEvent) => {
        if (!has(e)) return
        e.preventDefault()
        setOver(true)
      },
      onDragLeave: (e: React.DragEvent) => {
        if (e.currentTarget === e.target || !e.currentTarget.contains(e.relatedTarget as Node)) setOver(false)
      },
      onDrop: (e: React.DragEvent) => {
        if (!has(e)) return
        e.preventDefault()
        setOver(false)
        onFiles([...e.dataTransfer.files])
      },
    },
  }
}
