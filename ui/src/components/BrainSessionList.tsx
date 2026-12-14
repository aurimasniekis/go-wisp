import { Accordion, Badge, Group, Stack, Text } from '@mantine/core'
import type { Schemas } from '@/api/client'
import { AnchorLink } from '@/components/AnchorLink'
import { fmtAgo, fmtCost, fmtTime } from '@/lib/format'

/** A brain's sessions with their holds (subscriptions, watches, timers), question, workers and last error. */
export function BrainSessionList({ sessions, empty = 'No brain sessions yet.' }: { sessions: Schemas['BrainSessionView'][]; empty?: string }) {
  if (sessions.length === 0) return <Text size="sm" c="dimmed">{empty}</Text>
  return (
    <Accordion variant="contained" chevronPosition="left">
      {sessions.map((s) => {
        const holds = (s.subs?.length ?? 0) + (s.watches?.length ?? 0) + (s.timers?.length ?? 0)
        return (
          <Accordion.Item key={s.thread} value={s.thread}>
            <Accordion.Control>
              <Group gap={6} wrap="nowrap">
                <Badge color={s.state === 'running' ? 'location' : s.state === 'waiting' ? 'time' : 'gray'} variant="dot">{s.state}</Badge>
                <Text size="sm" lineClamp={1}>{s.purpose}</Text>
                {s.question && <Badge size="xs" color="time" variant="light">asked</Badge>}
                {s.error && <Badge size="xs" color="urgent" variant="light">error</Badge>}
              </Group>
            </Accordion.Control>
            <Accordion.Panel>
              <Stack gap={4}>
                <Text size="xs" c="dimmed">{s.origin}{s.ability ? ` · ${s.ability}` : ''}{s.routine ? ` · routine ${s.routine}` : ''} · started {fmtAgo(s.started)}</Text>
                <Text size="xs">{s.turns} turns · {s.notes} notes · {fmtCost(s.cost_usd)} · {holds} hold{holds === 1 ? '' : 's'}</Text>
                {s.subs?.map((h) => <Text key={h.id} size="xs" className="mono">sub {h.subject}{h.once ? ' (once)' : ''}: {h.note}</Text>)}
                {s.watches?.map((h) => <Text key={h.id} size="xs" className="mono">watch {h.name} {h.cond}{h.once ? ' (once)' : ''}: {h.note}</Text>)}
                {s.timers?.map((h) => <Text key={h.id} size="xs" className="mono">timer {h.cron || fmtTime(h.at)}: {h.note}</Text>)}
                {s.question && <Text size="xs">Asked: {s.question.text} (until {fmtTime(s.question.expires)})</Text>}
                {s.workers?.map((w) => (
                  <Text key={w} size="xs">Worker <AnchorLink size="xs" className="mono" to="/workers/$workerId" params={{ workerId: w }}>{w}</AnchorLink></Text>
                ))}
                {s.summary && <Text size="xs" c="dimmed">{s.summary}</Text>}
                {s.error && <Text size="xs" c="urgent.4">{s.error}</Text>}
              </Stack>
            </Accordion.Panel>
          </Accordion.Item>
        )
      })}
    </Accordion>
  )
}
