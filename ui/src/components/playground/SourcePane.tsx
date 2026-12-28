import { Badge, Box, Button, Card, Group, SegmentedControl, Slider, Stack, Text, Textarea, TextInput } from '@mantine/core'
import { IconPhone, IconPhoneOff, IconSend } from '@tabler/icons-react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useEffect, useRef, useState } from 'react'
import { api, unwrap } from '@/api/client'
import { AudioClip } from '@/components/AudioClip'
import { AttachButton, filesClasses, MessageFiles, PendingChips, useDrop } from '@/components/files/Files'
import { pastedFiles, useAttachments } from '@/components/files/useAttachments'
import { ProblemAlert } from '@/components/ProblemAlert'
import { fmtTime } from '@/lib/format'
import { unsent } from '@/lib/unsent'
import { describe } from '@/lib/items'
import type { Attachment } from '@/lib/upload'
import { audioParts, sourceLabel, type PaneLine, type PaneStyle, type PgAction } from '@/lib/playground'
import classes from './Pane.module.css'
import { useUnsaved } from '@/lib/unsaved'

const STYLE_LABEL: Record<PaneStyle, string> = { call: 'call', voice: 'voice note', desktop: 'desktop', api: 'API', chat: 'chat' }

/** Spoken text, with its audio tags shown as tags. */
function Spoken({ text }: { text: string }) {
  return (
    <Text size="sm" component="div">
      {audioParts(text).map((p, i) => (p.tag ? <Badge key={i} size="xs" color="mcp" variant="light" mx={2}>{p.tag}</Badge> : <span key={i}>{p.text}</span>))}
    </Text>
  )
}

/** The brain at work: a task the Front gave it, or one of the brain's own items (a wake, a tool call, a note). */
function BrainLine({ l }: { l: PaneLine }) {
  if (l.from === 'task') {
    return (
      <div className={classes.brain}>
        <Text size="xs" fw={600} c="mcp">{l.note ? 'To the brain' : 'Task for the brain'}{l.kind ? ` · ${l.kind}` : ''}{l.ran ? '' : ' · not run (the brain is off)'}</Text>
        <Text size="sm">{l.text}</Text>
      </div>
    )
  }
  const d = describe(l.item!)
  return (
    <div className={classes.brain}>
      <Text size="xs" fw={600} c="mcp">Brain · {d.title}</Text>
      {d.text && <Text size="xs" c="dimmed" lineClamp={4} title={d.text}>{d.text}</Text>}
      <Text size="xs" c="dimmed">{fmtTime(l.at)}</Text>
    </div>
  )
}

function Line({ l, style, operator }: { l: PaneLine; style: PaneStyle; operator: string }) {
  if (l.from === 'system') return <div className={classes.sys}>{l.text}</div>
  if (l.from === 'task' || l.from === 'brain') return <BrainLine l={l} />
  const spoken = style === 'voice' || style === 'call' || style === 'desktop'
  if (l.from === 'operator') {
    return (
      <div className={classes.me}>
        <MessageFiles operator={operator} files={l.files} />
        {l.text && <Text size="sm">{l.text}</Text>}
        <Text size="xs" c="dimmed" ta="right">{fmtTime(l.at)}{l.heard ? ' · simulated speech to text' : ''}{l.sttConf !== undefined ? ` · heard ${Math.round(l.sttConf * 100)}%` : ''}</Text>
      </div>
    )
  }
  return (
    <div className={classes.it}>
      <MessageFiles operator={operator} files={l.files} />
      {spoken ? <Spoken text={l.text} /> : <Text size="sm">{l.text}</Text>}
      {l.bubble && <div className={classes.bubble}>{l.bubble}</div>}
      {l.speech?.audio && <AudioClip id={l.speech.audio} label={`Spoken: ${l.text}`} />}
      {l.speech?.error && <Text size="xs" c="urgent.4">No audio: {l.speech.error}</Text>}
      <Text size="xs" c="dimmed">{fmtTime(l.at)} · {l.kind}{l.speech?.audio ? ` · ${l.speech.cached ? 'stored voice line' : 'new audio'}${l.speech.duration_ms ? ` · ${(l.speech.duration_ms / 1000).toFixed(1)} s` : ''}` : ''}{l.note ? ' · from a brain note' : ''}{style === 'voice' && l.kind !== 'call' ? ' · voice note' : ''}</Text>
    </div>
  )
}

/**
 * One source's pane: what the operator says there and what the assistant delivered there, styled as the source is
 * (chat, voice note, call, desktop companion, API). A spoken source sends a transcript with a speech-to-text
 * confidence; a call is started and ended here and takes lines only while it is on.
 */
export function SourcePane({ operator, source, summary, style, lines, live, busy, setBusy, dispatch, ensure }: {
  operator: string
  source: string
  summary?: string
  style: PaneStyle
  lines: PaneLine[]
  live: boolean
  busy: boolean
  setBusy: (b: boolean) => void
  dispatch: (a: PgAction) => void
  /** Starts the playground if it is not running. */
  ensure: () => Promise<void>
}) {
  const qc = useQueryClient()
  const [text, setText] = useState('')
  useUnsaved(!!text.trim())
  const [conf, setConf] = useState(0.95)
  const [mode, setMode] = useState<'typed' | 'spoken'>(style === 'desktop' ? 'typed' : 'spoken')
  const end = useRef<HTMLDivElement>(null)
  const speech = style === 'voice' || style === 'call' || (style === 'desktop' && mode === 'spoken')
  // Files go on written sources: a spoken one has nowhere to put them.
  const takesFiles = style === 'chat' || style === 'api'
  const files = useAttachments(takesFiles ? operator : null, 'playground')
  const drop = useDrop(files.add, takesFiles)
  // A block body: an effect's return value is its cleanup, and Chrome's scrollIntoView returns a Promise.
  useEffect(() => {
    end.current?.scrollIntoView?.({ block: 'nearest' })
  }, [lines.length])

  // Files and confidence are passed with the click: mutationFn is replaced only in an effect, after the send button shows.
  const send = useMutation({
    mutationFn: async ({ text: t, sent, sttConf }: { text: string; typed: string; sttConf?: number; sent: Attachment[]; chips: string[] }) => {
      await ensure()
      const key = `m${Date.now()}`
      dispatch({ type: 'sent', source, text: t, sttConf, at: new Date().toISOString(), key, files: sent.length ? sent : undefined })
      setBusy(true)
      try {
        return unwrap(await api.POST('/playground/{operator}/send', { params: { path: { operator } }, body: { source, text: t, stt_conf: sttConf, files: sent.length ? sent.map((a) => a.id) : undefined } }))
      } catch (err) {
        dispatch({ type: 'unsent', source, key })
        throw err
      }
    },
    onSuccess: (ev, m) => {
      setText((t) => unsent(t, m.typed))
      m.chips.forEach(files.remove)
      dispatch({ type: 'event', ev })
    },
    onSettled: () => setBusy(false),
  })
  const call = useMutation({
    mutationFn: async (active: boolean) => {
      await ensure()
      setBusy(true)
      return unwrap(await api.POST('/playground/{operator}/live', { params: { path: { operator } }, body: { source, active } }))
    },
    onSuccess: (ev) => {
      dispatch({ type: 'event', ev })
      void qc.invalidateQueries({ queryKey: ['playground'] })
    },
    onSettled: () => setBusy(false),
  })
  const canSend = (!!text.trim() || files.ids.length > 0) && !files.uploading && !busy && (style !== 'call' || live)
  const submit = () => canSend && send.mutate({ text: text.trim(), typed: text, sttConf: speech ? conf : undefined, sent: files.items.flatMap((p) => (p.att ? [p.att] : [])), chips: files.items.filter((p) => p.att).map((p) => p.key) })

  return (
    <Card p="sm" className={`${classes.pane} ${classes[style] ?? ''} ${drop.over ? filesClasses.drop : ''}`} aria-label={`Source ${source}`} component="section" {...drop.props}>
      <Group justify="space-between" mb={4} wrap="nowrap">
        <Group gap={6} wrap="nowrap">
          <Text size="sm" fw={600}>{sourceLabel(source)}</Text>
          <Badge variant="default">{STYLE_LABEL[style]}</Badge>
          {style === 'call' && (live ? <Badge color="location" variant="dot">on a call</Badge> : <Badge color="gray">no call</Badge>)}
        </Group>
        {style === 'call' && (
          <Button size="compact-xs" variant="light" color={live ? 'urgent' : 'location'} loading={call.isPending} disabled={busy && !call.isPending}
            leftSection={live ? <IconPhoneOff size={12} /> : <IconPhone size={12} />} onClick={() => call.mutate(!live)}>
            {live ? 'End call' : 'Start call'}
          </Button>
        )}
      </Group>
      <Text size="xs" c="dimmed" mb={4} lineClamp={2}>{summary ?? source}</Text>
      <Box className={classes.lines} role="log" aria-label={`${source} messages`}>
        {lines.length === 0 && <Text size="xs" c="dimmed" ta="center" mt="lg">Nothing here yet.</Text>}
        {lines.map((l) => <Line key={l.key} l={l} style={style} operator={operator} />)}
        <div ref={end} />
      </Box>
      <ProblemAlert error={send.error ?? call.error} />
      <PendingChips items={files.items} onRemove={files.remove} />
      <Stack gap={4} mt="xs">
        {style === 'desktop' && (
          <SegmentedControl size="xs" value={mode} onChange={(v) => setMode(v as 'typed' | 'spoken')} aria-label={`${source} input`}
            data={[{ value: 'typed', label: 'Typed' }, { value: 'spoken', label: 'Push to talk' }]} />
        )}
        {speech && (
          <Group gap="xs" wrap="nowrap">
            <Text size="xs" c="dimmed" w={110}>Heard with {Math.round(conf * 100)}%</Text>
            <Slider style={{ flex: 1 }} size="xs" min={0.3} max={1} step={0.01} value={conf} onChange={setConf} label={null} aria-label={`${source} speech-to-text confidence`} />
          </Group>
        )}
        <form onSubmit={(e) => { e.preventDefault(); submit() }}>
          <Group gap="xs" wrap="nowrap" align="flex-end">
            {takesFiles && <AttachButton onFiles={files.add} label={`Attach files on ${source}`} />}
            {style === 'voice' ? (
              <Textarea style={{ flex: 1 }} autosize minRows={1} maxRows={4} placeholder="The voice note's transcript" aria-label={`Message on ${source}`} value={text}
                onChange={(e) => setText(e.currentTarget.value)} onKeyDown={(e) => { if (e.key === 'Enter' && !e.shiftKey) { e.preventDefault(); submit() } }} />
            ) : (
              <TextInput style={{ flex: 1 }} aria-label={`Message on ${source}`} value={text} onChange={(e) => setText(e.currentTarget.value)}
                onPaste={takesFiles ? (e) => {
                  const f = pastedFiles(e)
                  if (f.length) {
                    e.preventDefault()
                    files.add(f)
                  }
                } : undefined}
                disabled={style === 'call' && !live}
                placeholder={style === 'call' ? (live ? 'Say a line of the call' : 'Start the call first') : speech ? 'What you said' : 'Type a message'} />
            )}
            <Button type="submit" disabled={!canSend} loading={send.isPending} aria-label={`Send on ${source}`}><IconSend size={14} /></Button>
          </Group>
        </form>
      </Stack>
    </Card>
  )
}
