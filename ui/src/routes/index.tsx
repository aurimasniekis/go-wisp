import { Badge, Card, Grid, Group, SimpleGrid, Skeleton, Stack, Text, Title, Tooltip, UnstyledButton } from '@mantine/core'
import { IconAlertTriangle, IconMessages, IconMessageStar } from '@tabler/icons-react'
import { createFileRoute, Link, useNavigate } from '@tanstack/react-router'
import { AnchorLink } from '@/components/AnchorLink'
import type { ReactNode } from 'react'
import type { Conversation } from '@/api/client'
import { useConversations, useFeedback, useSystem } from '@/api/queries'
import { ConversationBadges } from '@/components/conversation/ConversationBadges'
import { DataTable, type ColumnDef } from '@/components/DataTable'
import { ErrorAlert } from '@/components/ErrorAlert'
import { PageHeader } from '@/components/PageHeader'
import { fmtAgo, fmtDateTime } from '@/lib/format'

export const Route = createFileRoute('/')({ component: Overview })

/** Counting is by listing: the API has no count endpoint, so a full page reads as "200+". */
const COUNT_PAGE = 200

function count(items: unknown[] | undefined, more: boolean): string | undefined {
  if (!items) return undefined
  return more ? `${items.length}+` : String(items.length)
}

function Stat({ label, value, icon, color, link }: { label: string; value?: string; icon: ReactNode; color: string; link: ReactNode }) {
  return (
    <Card>
      <Group justify="space-between" align="flex-start">
        <Stack gap={2}>
          <Text size="xs" c="dimmed" tt="uppercase" fw={600}>{label}</Text>
          {value === undefined ? <Skeleton h={28} w={40} /> : <Text fz={28} fw={600} c={value !== '0' ? color : undefined}>{value}</Text>}
        </Stack>
        {icon}
      </Group>
      {link}
    </Card>
  )
}

const recentColumns: ColumnDef<Conversation>[] = [
  { header: 'Started', accessorKey: 'started_at', size: 130, enableSorting: false,
    cell: (c) => <Tooltip label={fmtDateTime(c.getValue<string>())}><Text size="sm">{fmtAgo(c.getValue<string>())}</Text></Tooltip> },
  { header: 'State', id: 'state', size: 170, enableSorting: false, cell: (c) => <ConversationBadges c={c.row.original} /> },
  { header: 'Origin', accessorKey: 'origin', size: 90, enableSorting: false },
  { header: 'Source', accessorKey: 'source', size: 130, enableSorting: false, cell: (c) => <Text size="sm" className="mono">{c.getValue<string>() || '—'}</Text> },
  { header: 'First', id: 'first', enableSorting: false, accessorFn: (c) => c.summary.first ?? '', cell: (c) => <Text size="sm" lineClamp={1}>{c.getValue<string>() || '—'}</Text> },
]

function Overview() {
  const sys = useSystem()
  const open = useConversations({ state: 'open', playground: 'false' }, COUNT_PAGE)
  const problems = useConversations({ problems: true, playground: 'false' }, COUNT_PAGE)
  const fb = useFeedback({ state: 'unresolved' }, COUNT_PAGE)
  const recent = useConversations({}, 10)
  const navigate = useNavigate()
  const first = <T,>(q: { data?: { pages: { items: T[]; next_before?: string }[] } }) => q.data?.pages[0]
  const s = sys.data

  return (
    <>
      <PageHeader title="Overview" description="What Wisp is doing now." />
      <ErrorAlert error={sys.error ?? open.error ?? fb.error} />
      <SimpleGrid cols={{ base: 1, sm: 3 }} mb="md">
        <Stat label="Open conversations" color="location.4" value={count(first(open)?.items, !!first(open)?.next_before)} icon={<IconMessages size={20} />}
          link={<AnchorLink to="/conversations" search={{ state: 'open', playground: 'false' }} size="xs" mt="xs" display="inline-block">Show them</AnchorLink>} />
        <Stat label="Unresolved feedback" color="time.4" value={count(first(fb)?.items, !!first(fb)?.next_before)} icon={<IconMessageStar size={20} />}
          link={<AnchorLink to="/feedback" size="xs" mt="xs" display="inline-block">Review it</AnchorLink>} />
        <Stat label="Conversations with problems" color="urgent.4" value={count(first(problems)?.items, !!first(problems)?.next_before)} icon={<IconAlertTriangle size={20} />}
          link={<AnchorLink to="/conversations" search={{ problems: true, playground: 'false' }} size="xs" mt="xs" display="inline-block">Show them</AnchorLink>} />
      </SimpleGrid>
      <Grid>
        <Grid.Col span={{ base: 12, lg: 8 }}>
        <Card>
          <Group justify="space-between" mb="sm">
            <Title order={5}>Recent conversations</Title>
            <UnstyledButton component={Link} to="/conversations" fz="xs" c="dimmed">All conversations</UnstyledButton>
          </Group>
          <DataTable view="overview.recent" data={first(recent)?.items ?? []} columns={recentColumns} caption="Recent conversations" getRowId={(c) => c.id}
            empty={recent.isPending ? 'Loading…' : 'No conversations yet.'} rowLabel={(c) => `Open conversation ${c.id}`}
            onRowClick={(c) => void navigate({ to: '/conversations/$conversationId', params: { conversationId: c.id }, search: {} })} />
        </Card>
        </Grid.Col>
        <Grid.Col span={{ base: 12, lg: 4 }}>
        <Card>
          <Title order={5} mb="sm">System</Title>
          {!s ? <Skeleton h={140} /> : (
            <Stack gap={6}>
              <Row k="Version"><Text size="sm" className="mono">{s.version}</Text></Row>
              <Row k="Schema"><Text size="sm" className="mono">{s.schema_version}</Text></Row>
              <Row k="Seeded from">{s.seeded ? <Tooltip label={`sha256 ${s.seeded.hash}`}><Text size="sm" className="mono">{s.seeded.from}</Text></Tooltip> : <Text size="sm" c="dimmed">—</Text>}</Row>
              {s.seeded && <Row k="Seeded"><Text size="sm">{fmtDateTime(s.seeded.at)}</Text></Row>}
              <Row k="Secrets">{s.secrets ? <Badge color="location">on</Badge> : <Tooltip label="No key-encryption key: set WISP_KEK_FILE or WISP_KEK"><Badge color="time">off</Badge></Tooltip>}</Row>
              <Row k="You are"><Text size="sm" className="mono">{s.actor}</Text></Row>
              <Row k="Kinds"><Text size="xs" c="dimmed" ta="right">{s.kinds.join(', ')}</Text></Row>
            </Stack>
          )}
        </Card>
        </Grid.Col>
      </Grid>
    </>
  )
}

function Row({ k, children }: { k: string; children: ReactNode }) {
  return (
    <Group justify="space-between" gap="xs" wrap="nowrap" align="flex-start">
      <Text size="sm" c="dimmed">{k}</Text>
      {children}
    </Group>
  )
}
