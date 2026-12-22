import { Badge, Button, Card, Group, Menu, Modal, Stack, Text, Textarea, Tooltip } from '@mantine/core'
import { IconChevronDown, IconMessageReply, IconThumbDown, IconThumbUp } from '@tabler/icons-react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useId, useState, type ReactNode } from 'react'
import { api, ifMatch, unwrap, type Feedback, type FeedbackState, type Thread } from '@/api/client'
import { ProblemAlert } from '@/components/ProblemAlert'
import { SaveLock, useDropWaiting } from '@/components/SaveLock'
import { needsNote, nextStates, STATE_COLOR, STATE_LABEL } from '@/lib/feedback'
import { fmtAgo, fmtDateTime } from '@/lib/format'
import { notifyOk } from '@/lib/notify'

function Rating({ r }: { r?: string }) {
  if (r === 'good') return <Badge color="location" leftSection={<IconThumbUp size={12} />}>good</Badge>
  if (r === 'bad') return <Badge color="urgent" leftSection={<IconThumbDown size={12} />}>bad</Badge>
  return null
}

function Comment({ f }: { f: Feedback }) {
  return (
    <Stack gap={4}>
      <Group gap={6}>
        <Text size="sm" fw={600}>{f.author}</Text>
        <Tooltip label={fmtDateTime(f.created_at)}><Text size="xs" c="dimmed">{fmtAgo(f.created_at)}</Text></Tooltip>
        <Rating r={f.rating} />
        {f.labels.map((l) => <Badge key={l} variant="outline" color="gray">{l}</Badge>)}
      </Group>
      {f.body && <Text size="sm" style={{ whiteSpace: 'pre-wrap' }}>{f.body}</Text>}
    </Stack>
  )
}

/** A feedback comment with its replies, its state and the actions on it: reply, acknowledge, resolve, won't fix, reopen. */
export function FeedbackThread({ thread, context }: { thread: Thread; context?: ReactNode }) {
  const qc = useQueryClient()
  const [replying, setReplying] = useState(false)
  const [reply, setReply] = useState('')
  const [moving, setMoving] = useState<FeedbackState | null>(null)
  const [note, setNote] = useState('')
  const refresh = () => {
    void qc.invalidateQueries({ queryKey: ['feedback'] })
    void qc.invalidateQueries({ queryKey: ['conversation', thread.conversation] })
    void qc.invalidateQueries({ queryKey: ['conversations'] })
  }

  const moveKey = [useId()]
  const dropMove = useDropWaiting(moveKey)
  const move = useMutation({
    mutationKey: moveKey,
    mutationFn: async ({ revision, ...to }: { revision: number; state: FeedbackState; resolution?: string }) =>
      unwrap(await api.PATCH('/feedback/{id}', { params: { path: { id: thread.id }, header: { 'If-Match': ifMatch(revision) } }, body: to })),
    onSuccess: (f) => {
      notifyOk(`Marked ${STATE_LABEL[f.state].toLowerCase()}`)
      setMoving(null)
      setNote('')
      refresh()
    },
  })
  const answerKey = [useId()]
  const dropAnswer = useDropWaiting(answerKey)
  const answer = useMutation({
    mutationKey: answerKey,
    mutationFn: async (body: string) => unwrap(await api.POST('/feedback', { body: { conversation: thread.conversation, parent: thread.id, body } })),
    onSuccess: () => {
      setReply('')
      setReplying(false)
      refresh()
    },
  })
  const pick = (s: FeedbackState) => {
    if (needsNote(s)) {
      setNote(thread.resolution ?? '')
      setMoving(s)
    } else move.mutate({ revision: thread.revision, state: s })
  }
  const closeMove = () => {
    dropMove()
    setMoving(null)
  }

  return (
    <Card p="sm" withBorder>
      <Stack gap="xs">
        <Group justify="space-between" align="flex-start" wrap="nowrap">
          <Comment f={thread} />
          <Menu position="bottom-end">
            <Menu.Target>
              <Button size="compact-xs" variant="light" color={STATE_COLOR[thread.state]} rightSection={<IconChevronDown size={12} />} loading={move.isPending}
                aria-label={`State: ${STATE_LABEL[thread.state]}. Change state`}>
                {STATE_LABEL[thread.state]}
              </Button>
            </Menu.Target>
            <Menu.Dropdown>
              {nextStates(thread.state).map((s) => (
                <Menu.Item key={s} onClick={() => pick(s)}>{s === 'open' ? 'Reopen' : s === 'acknowledged' ? 'Acknowledge' : s === 'resolved' ? 'Resolve…' : "Won't fix…"}</Menu.Item>
              ))}
            </Menu.Dropdown>
          </Menu>
        </Group>
        {context}
        {thread.resolution && (
          <Text size="sm" c="dimmed"><Text span fw={600} c={STATE_COLOR[thread.state]}>Resolution:</Text> {thread.resolution}</Text>
        )}
        {thread.replies.length > 0 && (
          <Stack gap="xs" pl="md" style={{ borderLeft: '2px solid var(--mantine-color-default-border)' }}>
            {thread.replies.map((r) => <Comment key={r.id} f={r} />)}
          </Stack>
        )}
        <ProblemAlert error={move.error} onReload={refresh} />
        {replying ? (
          <form onSubmit={(e) => { e.preventDefault(); if (reply.trim()) answer.mutate(reply.trim()) }}>
            <Stack gap="xs">
              <SaveLock save={answer} mutationKey={answerKey}>
                <Textarea aria-label="Reply" placeholder="Reply…" autosize minRows={2} autoFocus value={reply} onChange={(e) => setReply(e.currentTarget.value)} />
              </SaveLock>
              <ProblemAlert error={answer.error} />
              <Group gap="xs" justify="flex-end">
                <Button variant="default" onClick={() => { dropAnswer(); setReplying(false) }}>Cancel</Button>
                <Button type="submit" disabled={!reply.trim()} loading={answer.isPending}>Reply</Button>
              </Group>
            </Stack>
          </form>
        ) : (
          <Group><Button size="compact-xs" variant="subtle" leftSection={<IconMessageReply size={12} />} onClick={() => setReplying(true)}>Reply</Button></Group>
        )}
      </Stack>
      <Modal opened={moving !== null} onClose={closeMove} title={moving === 'resolved' ? 'Resolve' : "Won't fix"}>
        <form onSubmit={(e) => { e.preventDefault(); if (moving) move.mutate({ revision: thread.revision, state: moving, resolution: note.trim() }) }}>
          <Stack gap="sm">
            <SaveLock save={move} mutationKey={moveKey}>
              <Textarea label="Resolution note" autosize minRows={3} autoFocus value={note} onChange={(e) => setNote(e.currentTarget.value)}
                description={moving === 'resolved' ? 'What fixed it: a prompt version (front v4), a commit, a setting.' : 'Why it stays as it is.'} />
            </SaveLock>
            <ProblemAlert error={move.error} onReload={refresh} />
            <Group justify="flex-end" gap="xs">
              <Button variant="default" onClick={closeMove}>Cancel</Button>
              <Button type="submit" loading={move.isPending} color={moving === 'resolved' ? 'location' : 'gray'}>{moving === 'resolved' ? 'Resolve' : "Won't fix"}</Button>
            </Group>
          </Stack>
        </form>
      </Modal>
    </Card>
  )
}
