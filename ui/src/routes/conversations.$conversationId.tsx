import { Alert, Badge, Button, Card, Grid, Group, Modal, Skeleton, Stack, Text, Title, Tooltip } from '@mantine/core'
import { IconMessagePlus } from '@tabler/icons-react'
import { createFileRoute } from '@tanstack/react-router'
import { useMemo, useState } from 'react'
import type { Thread } from '@/api/client'
import { useConversation, useFeedback, useLiveConversation } from '@/api/queries'
import { AnchorLink } from '@/components/AnchorLink'
import { ConversationBadges } from '@/components/conversation/ConversationBadges'
import { ConversationContext, type ConversationView } from '@/components/conversation/context'
import { BrainThreadCard, FrontTurnCard, Line } from '@/components/conversation/Entries'
import { ErrorAlert } from '@/components/ErrorAlert'
import { FeedbackForm } from '@/components/feedback/FeedbackForm'
import { FeedbackThread } from '@/components/feedback/FeedbackThread'
import { PageHeader } from '@/components/PageHeader'
import { labelOptions } from '@/lib/feedback'
import { fmtCost, fmtDateTime, fmtMs, shortId } from '@/lib/format'
import { buildTimeline } from '@/lib/timeline'
import { callStats, spread } from '@/lib/voicestats'

export const Route = createFileRoute('/conversations/$conversationId')({
  validateSearch: (s: Record<string, unknown>): { item?: string } => ({ item: typeof s.item === 'string' && s.item ? s.item : undefined }),
  component: ConversationPage,
})

function ConversationPage() {
  const { conversationId } = Route.useParams()
  const { item: focus } = Route.useSearch()
  const q = useConversation(conversationId)
  // The conversation's own feedback_items carry no replies; the feedback list has whole threads.
  const fb = useFeedback({ conversation: conversationId }, 200)
  const [commenting, setCommenting] = useState<string | null>(null)
  const c = q.data
  const open = !!c && !c.ended_at
  useLiveConversation(conversationId, open)
  const threads = useMemo(() => fb.data?.pages.flatMap((p) => p.items) ?? [], [fb.data])
  const timeline = useMemo(() => buildTimeline(c?.items ?? [], c?.sessions ?? []), [c?.items, c?.sessions])
  const call = useMemo(() => callStats(c?.items ?? []), [c?.items])

  const view = useMemo<ConversationView>(() => {
    const byItem = new Map<string, Thread[]>()
    for (const t of threads) if (t.item) byItem.set(t.item, [...(byItem.get(t.item) ?? []), t])
    return { conversation: conversationId, operator: c?.operator, threads: byItem, focus, labels: labelOptions(threads.map((t) => t.labels)), comment: setCommenting }
  }, [threads, conversationId, focus, c?.operator])
  const whole = threads.filter((t) => !t.item)
  const orphans = threads.filter((t) => t.item && !c?.items.some((i) => i.id === t.item))

  return (
    <ConversationContext.Provider value={view}>
      <PageHeader
        title={
          <Group gap="xs">
            Conversation <Text span className="mono" c="dimmed" size="sm">{conversationId}</Text>
            {open && <Tooltip label="Still open: new items appear as they happen"><Badge variant="dot" color="location">Live</Badge></Tooltip>}
          </Group>
        }
        description={<AnchorLink to="/conversations" size="sm">All conversations</AnchorLink>}
        actions={<Button leftSection={<IconMessagePlus size={14} />} onClick={() => setCommenting('')} disabled={!c}>Feedback</Button>} />
      <ErrorAlert error={q.error} />
      {q.isPending && <Skeleton h={400} />}
      {c && (
        <Grid gutter="md">
          <Grid.Col span={{ base: 12, lg: 8 }}>
            <Stack gap="sm">
              {c.more && <Alert color="time">This conversation has more than {c.items.length} items; only the first {c.items.length} are shown.</Alert>}
              {timeline.length === 0 && <Text c="dimmed" size="sm">No items recorded.</Text>}
              {timeline.map((e) =>
                e.kind === 'turn' ? <FrontTurnCard key={`t${e.span}`} turn={e} />
                  : e.kind === 'brain' ? <BrainThreadCard key={`b${e.thread}`} thread={e} />
                    : <Card key={e.item.id} p="xs"><Line item={e.item} /></Card>,
              )}
            </Stack>
          </Grid.Col>
          <Grid.Col span={{ base: 12, lg: 4 }}>
            <Stack gap="sm" style={{ position: 'sticky', top: 56 }}>
              <Card>
                <Stack gap={6}>
                  <ConversationBadges c={c} />
                  {c.summary.first && <Text size="sm" fs="italic">“{c.summary.first}”</Text>}
                  <Facts rows={[
                    ['Operator', c.operator],
                    ['Origin', c.origin],
                    ['Source', c.source || '—'],
                    ['Started', fmtDateTime(c.started_at)],
                    ['Last activity', fmtDateTime(c.last_at)],
                    ['Ended', c.ended_at ? fmtDateTime(c.ended_at) : 'still open'],
                    ['Items', String(c.summary.items)],
                    ['Front turns', String(c.summary.turns)],
                    ['Brain sessions', String(c.summary.sessions)],
                    ['Cost', fmtCost(c.summary.cost_usd)],
                    ['Problems', String(c.summary.problems)],
                  ]} />
                  {call && (
                    <>
                      <Title order={6} mt={4}>Call timings</Title>
                      <Facts rows={callRows(call)} />
                    </>
                  )}
                  {c.follows && (
                    <Text size="xs">Follows <AnchorLink to="/conversations/$conversationId" params={{ conversationId: c.follows }} search={{}} className="mono">{shortId(c.follows)}</AnchorLink></Text>
                  )}
                </Stack>
              </Card>
              <Card>
                <Group justify="space-between" mb="xs">
                  <Title order={5}>Feedback on the conversation</Title>
                  <Badge variant="default">{whole.length}</Badge>
                </Group>
                <Stack gap="xs">
                  {whole.map((t) => <FeedbackThread key={t.id} thread={t} />)}
                  {orphans.map((t) => <FeedbackThread key={t.id} thread={t} context={<Text size="xs" c="dimmed">On item {shortId(t.item)} (not shown)</Text>} />)}
                  <ErrorAlert error={fb.error} />
                  <FeedbackForm conversation={conversationId} labels={view.labels} />
                </Stack>
              </Card>
            </Stack>
          </Grid.Col>
        </Grid>
      )}
      <Modal opened={commenting !== null} onClose={() => setCommenting(null)} title={commenting ? 'Feedback on this item' : 'Feedback on the conversation'}>
        {commenting !== null && (
          <Stack gap="xs">
            {commenting && <Text size="xs" c="dimmed" className="mono">{commenting}</Text>}
            <FeedbackForm conversation={conversationId} item={commenting || undefined} labels={view.labels} onDone={() => setCommenting(null)} autoFocus />
          </Stack>
        )}
      </Modal>
    </ConversationContext.Provider>
  )
}

/** A call's timings as rows: the median and, in brackets, the slowest. */
function callRows(s: NonNullable<ReturnType<typeof callStats>>): [string, string][] {
  const both = (xs: number[]) => {
    const v = spread(xs)
    return v ? `${fmtMs(v.median)} (slowest ${fmtMs(v.max)})` : '—'
  }
  const rows: [string, string][] = []
  if (s.greeting !== undefined) rows.push(['Connected → greeting', fmtMs(s.greeting)])
  if (s.firstHeard !== undefined) rows.push(['Connected → first words heard', fmtMs(s.firstHeard)])
  rows.push(
    [`Heard → answer playing (${s.answers.length})`, both(s.answers)],
    ['Last words → transcript', both(s.commits)],
    ['Making the audio', both(s.tts)],
  )
  return rows
}

function Facts({ rows }: { rows: [string, string][] }) {
  return (
    <Stack gap={2}>
      {rows.map(([k, v]) => (
        <Group key={k} justify="space-between" gap="xs" wrap="nowrap">
          <Text size="xs" c="dimmed">{k}</Text>
          <Tooltip label={v} disabled={v.length < 30}><Text size="xs" truncate maw={220}>{v}</Text></Tooltip>
        </Group>
      ))}
    </Stack>
  )
}
