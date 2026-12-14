import { Button, Center, Group, SegmentedControl, Skeleton, Stack, Text } from '@mantine/core'
import { createFileRoute, useNavigate } from '@tanstack/react-router'
import { useFeedback, type FeedbackStateFilter } from '@/api/queries'
import { AnchorLink } from '@/components/AnchorLink'
import { ErrorAlert } from '@/components/ErrorAlert'
import { FeedbackThread } from '@/components/feedback/FeedbackThread'
import { PageHeader } from '@/components/PageHeader'
import { shortId } from '@/lib/format'

const STATES = ['unresolved', 'open', 'acknowledged', 'resolved', 'wont_fix', 'all'] as const
type StateParam = (typeof STATES)[number]

export const Route = createFileRoute('/feedback')({
  validateSearch: (s: Record<string, unknown>): { state?: StateParam } => ({
    state: STATES.includes(s.state as StateParam) && s.state !== 'unresolved' ? (s.state as StateParam) : undefined,
  }),
  component: FeedbackPage,
})

function FeedbackPage() {
  const { state = 'unresolved' } = Route.useSearch()
  const navigate = useNavigate({ from: Route.fullPath })
  const q = useFeedback({ state: state === 'all' ? undefined : (state as FeedbackStateFilter) })
  const threads = q.data?.pages.flatMap((p) => p.items) ?? []

  return (
    <>
      <PageHeader title="Feedback" description="Comments on conversations and their items, newest first. Resolving one can name the prompt version that fixed it." />
      <Group mb="md">
        <SegmentedControl aria-label="Feedback state" value={state} onChange={(v) => void navigate({ search: { state: v === 'unresolved' ? undefined : (v as StateParam) } })}
          data={[
            { value: 'unresolved', label: 'Unresolved' }, { value: 'open', label: 'Open' }, { value: 'acknowledged', label: 'Acknowledged' },
            { value: 'resolved', label: 'Resolved' }, { value: 'wont_fix', label: "Won't fix" }, { value: 'all', label: 'All' },
          ]} />
      </Group>
      <ErrorAlert error={q.error} />
      {q.isPending && <Stack>{[0, 1, 2].map((i) => <Skeleton key={i} h={90} />)}</Stack>}
      {q.data && threads.length === 0 && <Text c="dimmed" size="sm" ta="center" py="xl">No {state === 'all' ? '' : state === 'wont_fix' ? "won't fix " : `${state} `}feedback.</Text>}
      <Stack gap="sm">
        {threads.map((t) => (
          <FeedbackThread key={t.id} thread={t} context={
            <Text size="xs" c="dimmed">
              On <AnchorLink to="/conversations/$conversationId" params={{ conversationId: t.conversation }} search={{ item: t.item }} size="xs" className="mono">
                {t.item ? `item ${shortId(t.item)}` : `conversation ${shortId(t.conversation)}`}
              </AnchorLink>
              {t.item && <> in conversation <span className="mono">{shortId(t.conversation)}</span></>}
            </Text>
          } />
        ))}
      </Stack>
      {q.hasNextPage && (
        <Center mt="md"><Button variant="default" loading={q.isFetchingNextPage} onClick={() => void q.fetchNextPage()}>Load older</Button></Center>
      )}
    </>
  )
}
