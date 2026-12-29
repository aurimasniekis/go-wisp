import { ActionIcon, Box, Group, Indicator, Menu, Paper, Text, Textarea, Tooltip, UnstyledButton } from '@mantine/core'
import { useMediaQuery } from '@mantine/hooks'
import { IconCheck, IconChevronDown, IconDots, IconMessageCircle, IconMinus, IconSend } from '@tabler/icons-react'
import { useMutation } from '@tanstack/react-query'
import { useEffect, useRef, useState, type PointerEvent as ReactPointerEvent } from 'react'
import { api, idempotencyKey, unwrap, type Schemas } from '@/api/client'
import { useResources } from '@/api/queries'
import { API_PREFIX } from '@/api/session'
import { ErrorAlert } from '@/components/ErrorAlert'
import { AttachButton, filesClasses, MessageFiles, PendingChips, useDrop } from '@/components/files/Files'
import { pastedFiles, useAttachments } from '@/components/files/useAttachments'
import { fmtTime } from '@/lib/format'
import { notifyError } from '@/lib/notify'
import { unsent } from '@/lib/unsent'
import { followStream, refused } from '@/lib/stream'
import { useTabVisible } from '@/lib/useTabVisible'
import classes from './ChatDock.module.css'
import { DEFAULT, MIN_H, MIN_W, useDock, type DockState, type Source } from './dock'
import { useSeen } from './seen'
import { useHeld, useUnsaved } from '@/lib/unsaved'

type Message = Schemas['WebchatMessage']
/** A send: the chat, the message, what the box held and the chips it takes, and the key it goes under. */
type Sending = { operator: string; source: Source; text: string; typed: string; files: string[]; chips: string[]; key: string }
type Conn = 'connecting' | 'live' | 'down' | 'refused'
const CONN: Record<Conn, string> = { connecting: 'connecting', live: 'connected', down: 'disconnected', refused: 'no access' }
/** The operator's web chat as it arrives: the stream sends what this server keeps, then each new line. */
function useChat(operator: string | null, source: Source) {
  const [msgs, setMsgs] = useState<Message[]>([])
  const [conn, setConn] = useState<Conn>('connecting')
  const visible = useTabVisible()
  const last = useRef(0)
  const ids = useRef(new Set<string>())
  // The keys of the operator's lines that came, of every chat shown: a send under one of them arrived.
  const arrived = useRef(new Set<string>())
  useEffect(() => {
    setMsgs([])
    last.current = 0
    ids.current.clear()
  }, [operator, source])
  useEffect(() => {
    if (!operator || !visible || typeof EventSource === 'undefined') return
    const chat = `${API_PREFIX}/chat/${encodeURIComponent(operator)}`
    // Set when this effect is over: a check that is still out then says nothing about the chat shown now.
    let left = false
    const stop = followStream({
      url: () => `${chat}/stream?source=${source}&after=${last.current}`,
      onOpen: () => setConn('live'),
      onError: (closed) => setConn(closed ? 'down' : 'connecting'),
      // Signed out, or the operator is no longer this account's: asking again changes nothing. A check that never answers
      // is given up after 10 s.
      mayRetry: () =>
        api
          .GET('/chat/{operator}/messages', {
            params: { path: { operator }, query: { source, after: last.current } },
            signal: AbortSignal.timeout(10_000),
          })
          .then(
            ({ response, error }) => {
              if (!refused(response, error)) return true
              if (!left) setConn('refused')
              return false
            },
            () => true,
          ),
      listen: (es) =>
        es.addEventListener('message', (ev) => {
          const m = JSON.parse((ev as MessageEvent<string>).data) as Message
          // Where to resume. The numbers only say that: after a restart of wisp a line it had can come again under a
          // new one, and with its clock set back new lines can have lower ones.
          last.current = m.seq
          if (m.key) arrived.current.add(m.key)
          if (ids.current.has(m.id)) return
          ids.current.add(m.id)
          setMsgs((all) => [...all, m])
        }),
    })
    return () => {
      left = true
      stop()
    }
  }, [operator, source, visible])
  return { msgs, conn, arrived }
}

const channelName = (c: string) => c.charAt(0).toUpperCase() + c.slice(1)

function Line({ m, operator, first }: { m: Message; operator: string; first: boolean }) {
  if (m.from === 'system') return <div className={classes.sys}>{m.text}</div>
  const mine = m.from === 'operator'
  return (
    <div className={`${classes.row} ${mine ? classes.mine : ''} ${first ? classes.first : ''}`}>
      <Tooltip label={`${fmtTime(m.at)}${mine && m.by ? ` · ${m.by}` : ''}${m.kind === 'send' ? ' · on its own' : ''}`} position={mine ? 'left' : 'right'} openDelay={400}>
        <div className={mine ? classes.me : classes.it}>
          <MessageFiles operator={operator} files={m.files} />
          {m.text && <Text size="sm" className={classes.text}>{m.text}</Text>}
          {m.for && <Text size="xs" c="dimmed">Meant for {channelName(m.for)}</Text>}
        </div>
      </Tooltip>
    </div>
  )
}

/** Dragging the window's top or left edge (or its top-left corner) resizes it; it stays anchored bottom right. */
function useResize(state: DockState, set: (s: DockState) => void) {
  return (edges: { x: boolean; y: boolean }) => (e: ReactPointerEvent) => {
    e.preventDefault()
    const start = { x: e.clientX, y: e.clientY, w: state.w, h: state.h }
    const move = (ev: PointerEvent) => {
      const maxW = window.innerWidth - 32
      const maxH = window.innerHeight - 72
      set({
        ...state,
        w: edges.x ? Math.round(Math.min(maxW, Math.max(MIN_W, start.w + start.x - ev.clientX))) : state.w,
        h: edges.y ? Math.round(Math.min(maxH, Math.max(MIN_H, start.h + start.y - ev.clientY))) : state.h,
      })
    }
    const up = () => {
      window.removeEventListener('pointermove', move)
      window.removeEventListener('pointerup', up)
      document.body.style.userSelect = ''
    }
    document.body.style.userSelect = 'none'
    window.addEventListener('pointermove', move)
    window.addEventListener('pointerup', up)
  }
}

/**
 * The web chat as a messenger: a bubble at the bottom right of every page that opens a window, resizable from its
 * top and left edges, talking to an operator's live assistant on web_chat (docs/gateways.md, "Web chat"). While it is
 * closed the bubble counts the answers that came.
 */
export function ChatDock() {
  const [state, setState] = useDock()
  const mobile = useMediaQuery('(max-width: 48em)') ?? false
  const operators = useResources('operator')
  const operator = (state.operator && operators.data?.some((o) => o.id === state.operator) ? state.operator : operators.data?.[0]?.id) ?? null
  const { msgs, conn, arrived } = useChat(operator, state.source)
  // What came while the window was closed; the first load counts as read. What was meant for another channel is new
  // until this browser has shown it (where it can't remember that, it counts as the rest does).
  const [read, setRead] = useState(0)
  const loaded = useRef(false)
  useEffect(() => {
    if (!loaded.current && msgs.length) {
      loaded.current = true
      setRead(msgs.length)
    }
  }, [msgs.length])
  const { seen, mark } = useSeen(operator)
  useEffect(() => {
    if (!state.open) return
    setRead(msgs.length)
    mark(msgs.filter((m) => m.for).map((m) => m.id))
    // mark is new on every render; what it marks changes only with these.
  }, [state.open, msgs]) // eslint-disable-line react-hooks/exhaustive-deps
  const unread = state.open ? 0 : msgs.filter((m, i) => (m.for && seen ? !seen(m.id) : i >= read && m.from !== 'operator')).length

  const [text, setText] = useState('')
  const end = useRef<HTMLDivElement>(null)
  useUnsaved(!!text.trim())
  // A held page asks to copy the text: a closed window must not hide it.
  const held = useHeld()
  useEffect(() => {
    if (held && text.trim() && !state.open) setState({ ...state, open: true })
    // Once, when the page is held: it can be closed again.
  }, [held]) // eslint-disable-line react-hooks/exhaustive-deps
  const input = useRef<HTMLTextAreaElement>(null)
  useEffect(() => {
    if (state.open) end.current?.scrollIntoView?.({ block: 'nearest' })
  }, [msgs.length, state.open])
  useEffect(() => {
    // It can open by itself (a held page): somebody typing in another field keeps the focus.
    if (state.open && !document.activeElement?.matches('input, textarea, [contenteditable="true"]')) input.current?.focus()
  }, [state.open])
  const files = useAttachments(operator, state.source)
  const drop = useDrop(files.add, !!operator)
  // Each send that failed, by what was sent. Its answer may be all that was lost, so the same message sent again carries
  // the same key and wisp takes it once. It is kept while the box still holds that text, and until the line with its key
  // comes: the same words typed anew, or sent after it arrived, are a new message.
  const failed = useRef(new Map<string, Sending>())
  const content = (m: { operator: string; source: Source; text: string; files: string[] }) => JSON.stringify([m.operator, m.source, m.text, m.files])
  // The keys whose text the box has let go of: what it holds since is not cut again.
  const cleared = useRef(new Set<string>())
  // A message that wisp has: what was sent goes from the box. byLine: its line says so, not the send's answer, and what
  // was typed meanwhile may be another message that starts the same, so only what is exactly the sent text goes.
  const sent = (m: Sending, byLine = false) => {
    failed.current.delete(content(m))
    if (cleared.current.has(m.key)) return
    cleared.current.add(m.key)
    // Only what was sent goes: what was typed or attached meanwhile, for this chat or another, stays. In another chat
    // the box holds that chat's text, so it is cleared only when it is exactly what was sent.
    setText((t) => (isShown(m) && !byLine ? unsent(t, m.typed) : t.trim() === m.text ? '' : t))
    m.chips.forEach(files.remove)
  }
  // What to send, and to which chat, is passed with the click: mutationFn is replaced only in an effect, after the send
  // button shows.
  const send = useMutation({
    mutationFn: async (m: Sending) =>
      unwrap(await api.POST('/chat/{operator}/messages', { params: { path: { operator: m.operator } }, body: { text: m.text, source: m.source, files: m.files.length ? m.files : undefined, key: m.key } })),
    onError: (e, m) => {
      // Its line can come before the failure does.
      if (arrived.current.has(m.key)) return sent(m, true)
      failed.current.set(content(m), m)
      // The composer says it, but only in an open window that shows its chat.
      if (!state.open || !isShown(m)) notifyError(e, 'Chat: the message was not sent')
    },
    onSuccess: (_, m) => sent(m),
  })
  useEffect(() => {
    for (const m of failed.current.values()) if (arrived.current.has(m.key)) sent(m, true)
    // sent is new on every render; what has arrived changes only with msgs.
  }, [msgs]) // eslint-disable-line react-hooks/exhaustive-deps
  const isShown = (m: { operator: string; source: Source }) => m.operator === operator && m.source === state.source
  const waiting = msgs.length > 0 && msgs[msgs.length - 1].from === 'operator'
  const canSend = !!operator && (!!text.trim() || files.ids.length > 0) && !files.uploading && !send.isPending
  const submit = () => {
    if (!canSend) return
    const m = { operator, source: state.source, text: text.trim(), typed: text, files: files.ids, chips: files.items.filter((p) => p.att).map((p) => p.key) }
    const kept = failed.current.get(content(m))?.key
    send.mutate({ ...m, key: kept && !arrived.current.has(kept) ? kept : idempotencyKey() })
  }
  const edited = (value: string) => {
    setText(value)
    for (const [sent, f] of failed.current) if (value.trim() !== f.text) failed.current.delete(sent)
  }
  const resize = useResize(state, setState)
  const set = (patch: Partial<DockState>) => setState({ ...state, ...patch })

  if (!state.open) {
    return (
      <Box className={classes.launcher}>
        <Indicator label={unread} size={18} color="urgent" disabled={unread === 0} offset={6}>
          <Tooltip label="Chat with the assistant" position="left">
            <ActionIcon size={56} radius="xl" variant="filled" aria-label={unread ? `Open the chat, ${unread} new` : 'Open the chat'} onClick={() => set({ open: true })} className={classes.bubble}>
              <IconMessageCircle size={28} />
            </ActionIcon>
          </Tooltip>
        </Indicator>
      </Box>
    )
  }

  const status = CONN[conn]
  return (
    <Paper shadow="xl" withBorder radius={mobile ? 0 : 'lg'} className={`${classes.window} ${drop.over ? filesClasses.drop : ''}`} component="section" aria-label="Web chat"
      style={mobile ? undefined : { width: state.w, height: state.h }} data-mobile={mobile || undefined} {...drop.props}
      onKeyDown={(e) => { if (e.key === 'Escape') set({ open: false }) }}>
      {!mobile && (
        <>
          <div className={classes.edgeTop} onPointerDown={resize({ x: false, y: true })} aria-hidden />
          <div className={classes.edgeLeft} onPointerDown={resize({ x: true, y: false })} aria-hidden />
          <div className={classes.corner} onPointerDown={resize({ x: true, y: true })} aria-hidden />
        </>
      )}
      <Group className={classes.header} justify="space-between" wrap="nowrap" gap="xs">
        <Group gap="xs" wrap="nowrap" style={{ minWidth: 0 }}>
          <Indicator position="bottom-end" size={9} offset={4} color={conn === 'live' ? 'location' : conn === 'down' || conn === 'refused' ? 'urgent' : 'gray'} withBorder>
            <div className={classes.avatar}><IconMessageCircle size={18} /></div>
          </Indicator>
          <Box style={{ minWidth: 0 }}>
            <Menu position="bottom-start" disabled={(operators.data?.length ?? 0) < 2}>
              <Menu.Target>
                <UnstyledButton aria-label="Operator">
                  <Group gap={4} wrap="nowrap">
                    <Text size="sm" fw={600} truncate>{operator ?? 'No operator'}</Text>
                    {(operators.data?.length ?? 0) > 1 && <IconChevronDown size={12} />}
                  </Group>
                </UnstyledButton>
              </Menu.Target>
              <Menu.Dropdown>
                {operators.data?.map((o) => (
                  <Menu.Item key={o.id} onClick={() => set({ operator: o.id })} rightSection={o.id === operator ? <IconCheck size={14} /> : undefined}>{o.id}</Menu.Item>
                ))}
              </Menu.Dropdown>
            </Menu>
            <Text size="xs" c="dimmed" truncate>{state.source === 'api' ? 'API channel' : 'Web chat'} · {status}</Text>
          </Box>
        </Group>
        <Group gap={2} wrap="nowrap">
          <Menu position="bottom-end" width={240}>
            <Menu.Target>
              <ActionIcon variant="subtle" color="gray" aria-label="Chat options"><IconDots size={16} /></ActionIcon>
            </Menu.Target>
            <Menu.Dropdown>
              <Menu.Label>Channel</Menu.Label>
              <Menu.Item onClick={() => set({ source: 'web_chat' })} rightSection={state.source === 'web_chat' ? <IconCheck size={14} /> : undefined}>Web chat</Menu.Item>
              <Menu.Item onClick={() => set({ source: 'api' })} rightSection={state.source === 'api' ? <IconCheck size={14} /> : undefined}>API (what programs see)</Menu.Item>
              {!mobile && (
                <>
                  <Menu.Divider />
                  <Menu.Item onClick={() => set({ w: DEFAULT.w, h: DEFAULT.h })}>Reset the size</Menu.Item>
                </>
              )}
            </Menu.Dropdown>
          </Menu>
          <Tooltip label="Minimize (Esc)">
            <ActionIcon variant="subtle" color="gray" aria-label="Minimize the chat" onClick={() => set({ open: false })}><IconMinus size={16} /></ActionIcon>
          </Tooltip>
        </Group>
      </Group>
      <Box className={classes.lines} role="log" aria-label="Chat messages">
        <ErrorAlert error={operators.error} />
        {msgs.length === 0 && (
          <Text size="sm" c="dimmed" ta="center" mt="xl" px="md">
            Talk to {operator ?? 'the'} assistant: the same assistant, brain and memory as on Telegram. What is said here is kept until wisp restarts, and in the conversations.
          </Text>
        )}
        {msgs.map((m, i) => <Line key={m.id} m={m} operator={operator!} first={i === 0 || msgs[i - 1].from !== m.from} />)}
        {waiting && (
          <div className={classes.row}>
            <div className={`${classes.it} ${classes.typing}`} aria-label="The assistant is thinking…"><span /><span /><span /></div>
          </div>
        )}
        <div ref={end} />
      </Box>
      <Box className={classes.composer}>
        <ErrorAlert error={send.variables && isShown(send.variables) && !arrived.current.has(send.variables.key) ? send.error : null} />
        <PendingChips items={files.items} onRemove={files.remove} />
        <Group gap={4} align="flex-end" wrap="nowrap">
          <AttachButton onFiles={files.add} disabled={!operator} />
          <Textarea ref={input} aria-label="Message" placeholder="Aa" autosize minRows={1} maxRows={6} size="sm" radius="xl" style={{ flex: 1 }} value={text}
            onChange={(e) => edited(e.currentTarget.value)}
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
          <ActionIcon size={36} radius="xl" variant={canSend ? 'filled' : 'subtle'} aria-label="Send" disabled={!canSend} loading={send.isPending} onClick={submit}>
            <IconSend size={18} />
          </ActionIcon>
        </Group>
      </Box>
    </Paper>
  )
}
