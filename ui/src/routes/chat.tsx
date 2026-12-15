import { Badge, Box, Button, Card, Group, SegmentedControl, Select, Stack, Text, Textarea } from '@mantine/core'
import { IconSend } from '@tabler/icons-react'
import { useMutation } from '@tanstack/react-query'
import { createFileRoute } from '@tanstack/react-router'
import { useEffect, useRef, useState } from 'react'
import { api, unwrap, type Schemas } from '@/api/client'
import { useResources } from '@/api/queries'
import { API_PREFIX } from '@/api/session'
import { ErrorAlert } from '@/components/ErrorAlert'
import { AttachButton, filesClasses, MessageFiles, PendingChips, useDrop } from '@/components/files/Files'
import { pastedFiles, useAttachments } from '@/components/files/useAttachments'
import { PageHeader } from '@/components/PageHeader'
import classes from '@/components/playground/Pane.module.css'
import { useTabVisible } from '@/lib/useTabVisible'
import { fmtTime } from '@/lib/format'

export const Route = createFileRoute('/chat')({ component: Chat })

type Message = Schemas['WebchatMessage']

type Conn = 'connecting' | 'live' | 'down'

type Source = 'web_chat' | 'api'

/** The operator's web chat as it arrives: the stream sends what this server keeps, then each new line. */
function useChat(operator: string | null, source: Source) {
  const [msgs, setMsgs] = useState<Message[]>([])
  const [conn, setConn] = useState<Conn>('connecting')
  const visible = useTabVisible()
  const last = useRef(0)
  useEffect(() => {
    setMsgs([])
    last.current = 0
  }, [operator, source])
  useEffect(() => {
    if (!operator || !visible) return
    const es = new EventSource(`${API_PREFIX}/chat/${encodeURIComponent(operator)}/stream?source=${source}&after=${last.current}`)
    es.onopen = () => setConn('live')
    es.onerror = () => setConn(es.readyState === EventSource.CLOSED ? 'down' : 'connecting')
    es.addEventListener('message', (ev) => {
      const m = JSON.parse((ev as MessageEvent<string>).data) as Message
      if (m.seq <= last.current) return
      last.current = m.seq
      setMsgs((all) => [...all, m])
    })
    return () => es.close()
  }, [operator, source, visible])
  return { msgs, conn }
}

function Line({ m, operator }: { m: Message; operator: string }) {
  if (m.from === 'system') return <div className={classes.sys}>{m.text}</div>
  return (
    <div className={m.from === 'operator' ? classes.me : classes.it}>
      <MessageFiles operator={operator} files={m.files} />
      {m.text && <Text size="sm" style={{ whiteSpace: 'pre-wrap' }}>{m.text}</Text>}
      <Text size="xs" c="dimmed" ta={m.from === 'operator' ? 'right' : undefined}>
        {fmtTime(m.at)}{m.from === 'operator' && m.by ? ` · ${m.by}` : ''}{m.kind === 'send' ? ' · on its own' : ''}
      </Text>
    </div>
  )
}

/** Talking to an operator's live assistant on web_chat, as Telegram does on telegram_chat (docs/gateways.md, "Web chat"). */
function Chat() {
  const operators = useResources('operator')
  const [picked, setPicked] = useState<string | null>(null)
  const operator = picked ?? operators.data?.[0]?.id ?? null
  const [source, setSource] = useState<Source>('web_chat')
  const { msgs, conn } = useChat(operator, source)
  const [text, setText] = useState('')
  const end = useRef<HTMLDivElement>(null)
  useEffect(() => {
    end.current?.scrollIntoView?.({ block: 'nearest' })
  }, [msgs.length])
  const files = useAttachments(operator, source)
  const drop = useDrop(files.add, !!operator)
  const send = useMutation({
    mutationFn: async (t: string) => unwrap(await api.POST('/chat/{operator}/messages', { params: { path: { operator: operator! } }, body: { text: t, source, files: files.ids.length ? files.ids : undefined } })),
    onSuccess: () => {
      setText('')
      files.clear()
    },
  })
  // Waiting for an answer: the last line is the operator's.
  const waiting = msgs.length > 0 && msgs[msgs.length - 1].from === 'operator'
  const canSend = !!operator && (!!text.trim() || files.ids.length > 0) && !files.uploading && !send.isPending
  const submit = () => canSend && send.mutate(text.trim())

  return (
    <Stack>
      <PageHeader title="Chat" description="Talk to an operator's live assistant: the same assistant, brain and memory as on Telegram, not the playground's. The API channel is what programs see (terse answers)." />
      <ErrorAlert error={operators.error} />
      <Group>
        <Select label="Operator" data={(operators.data ?? []).map((o) => ({ value: o.id, label: o.id }))} value={operator} onChange={setPicked} allowDeselect={false} w={240} />
        <SegmentedControl mt={22} aria-label="Channel" value={source} onChange={(v) => setSource(v as Source)} data={[{ value: 'web_chat', label: 'Web chat' }, { value: 'api', label: 'API' }]} />
        {operator && <Badge mt={22} variant="dot" color={conn === 'live' ? 'location' : conn === 'down' ? 'urgent' : 'gray'}>{conn === 'live' ? 'connected' : conn === 'down' ? 'disconnected' : 'connecting'}</Badge>}
      </Group>
      <Card p="sm" className={`${classes.pane} ${drop.over ? filesClasses.drop : ''}`} component="section" aria-label="Web chat" {...drop.props}>
        <Box className={classes.lines} role="log" aria-label="Chat messages">
          {msgs.length === 0 && <Text size="sm" c="dimmed">No messages yet. What is said here is kept in memory until wisp restarts, and in the conversations.</Text>}
          {msgs.map((m) => <Line key={m.seq} m={m} operator={operator!} />)}
          {waiting && <Text size="xs" c="dimmed">The assistant is thinking…</Text>}
          <div ref={end} />
        </Box>
        <ErrorAlert error={send.error} />
        <PendingChips items={files.items} onRemove={files.remove} />
        <Group mt="xs" align="flex-end" wrap="nowrap">
          <AttachButton onFiles={files.add} disabled={!operator} />
          <Textarea aria-label="Message" placeholder="Write a message, or drop or paste files" autosize minRows={1} maxRows={6} style={{ flex: 1 }} value={text}
            onChange={(e) => setText(e.currentTarget.value)}
            onPaste={(e) => {
              const f = pastedFiles(e)
              if (f.length) {
                e.preventDefault()
                files.add(f)
              }
            }}
            onKeyDown={(e) => {
              if (e.key === 'Enter' && !e.shiftKey) {
                e.preventDefault()
                submit()
              }
            }} />
          <Button leftSection={<IconSend size={14} />} disabled={!canSend} loading={send.isPending} onClick={submit}>Send</Button>
        </Group>
      </Card>
    </Stack>
  )
}
