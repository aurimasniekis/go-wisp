import { Badge, CopyButton, Group, Stack, Table, Text, TextInput, Title, Tooltip, UnstyledButton } from '@mantine/core'
import { useState } from 'react'
import type { Schemas } from '@/api/client'
import { fmtAgo, fmtDateTime } from '@/lib/format'

type World = Schemas['AssistantWorld']

const json = (v: unknown) => (v === undefined ? '' : JSON.stringify(v))

/** A rule snippet, copied on click. */
function Snippet({ code }: { code: string }) {
  return (
    <CopyButton value={code}>
      {({ copied, copy }) => (
        <Tooltip label={copied ? 'Copied' : 'Copy for a rule'}>
          <UnstyledButton onClick={copy}><Text size="sm" className="mono" c={copied ? 'location.4' : undefined}>{code}</Text></UnstyledButton>
        </Tooltip>
      )}
    </CopyButton>
  )
}

/**
 * What a live assistant knows of its operator's world: the status it gives, the Pulse states, and the latest event of
 * each subject. The status rules (Configuration › Status, a field's expr) read the states and events as shown, so each
 * name copies as the expression that reads it.
 */
export function PulseWorld({ world }: { world: World }) {
  const [filter, setFilter] = useState('')
  const f = filter.trim().toLowerCase()
  const events = world.events.filter((e) => !f || e.subject.toLowerCase().includes(f))
  const fields = [...new Set([...world.fields, ...Object.keys(world.direct), ...Object.keys(world.computed)])]
  return (
    <Stack gap="md">
      <Stack gap={4}>
        <Title order={6}>Status</Title>
        {fields.length === 0 ? <Text size="sm" c="dimmed">No status yet.</Text> : (
          <Table verticalSpacing={4} aria-label="Status">
            <Table.Tbody>
              {fields.map((name) => {
                const computed = world.fields.includes(name)
                const value = computed ? world.computed[name] : world.direct[name]
                const problem = world.problems?.[name]
                return (
                  <Table.Tr key={name}>
                    <Table.Td w={140}><Text size="sm" className="mono">{name}</Text></Table.Td>
                    <Table.Td><Text size="sm" fw={500}>{value || '—'}</Text></Table.Td>
                    <Table.Td w={120}><Badge size="xs" variant={computed ? 'light' : 'default'}>{computed ? 'from a rule' : 'set directly'}</Badge></Table.Td>
                    <Table.Td>{problem && <Text size="xs" c="urgent.4">{problem}</Text>}</Table.Td>
                  </Table.Tr>
                )
              })}
            </Table.Tbody>
          </Table>
        )}
      </Stack>
      <Stack gap={4}>
        <Title order={6}>States</Title>
        {world.states.length === 0 ? <Text size="sm" c="dimmed">No states read yet.</Text> : (
          <Table verticalSpacing={4} aria-label="States">
            <Table.Tbody>
              {world.states.map((s) => (
                <Table.Tr key={s.name}>
                  <Table.Td><Snippet code={`states["${s.name}"]`} /></Table.Td>
                  <Table.Td><Text size="sm" className="mono" c={s.active ? undefined : 'dimmed'} lineClamp={2}>{json(s.value)}</Text></Table.Td>
                  <Table.Td w={130}>{s.since && <Tooltip label={fmtDateTime(s.since)}><Text size="xs" c="dimmed">{fmtAgo(s.since)}</Text></Tooltip>}</Table.Td>
                </Table.Tr>
              ))}
            </Table.Tbody>
          </Table>
        )}
      </Stack>
      <Stack gap={4}>
        <Group justify="space-between">
          <Title order={6}>Latest event per subject</Title>
          <TextInput size="xs" placeholder="Filter subjects" aria-label="Filter subjects" value={filter} onChange={(e) => setFilter(e.currentTarget.value)} />
        </Group>
        {events.length === 0 ? <Text size="sm" c="dimmed">{world.events.length === 0 ? 'No events since wisp started.' : 'No subject matches.'}</Text> : (
          <Table verticalSpacing={4} aria-label="Events">
            <Table.Tbody>
              {events.map((e) => (
                <Table.Tr key={e.subject}>
                  <Table.Td><Snippet code={`events["${e.subject}"].data`} /></Table.Td>
                  <Table.Td><Tooltip label={<Text size="xs" className="mono" style={{ whiteSpace: 'pre-wrap' }}>{JSON.stringify(e.data ?? {}, null, 2)}</Text>} multiline maw={480}>
                    <Text size="xs" className="mono" c="dimmed" lineClamp={1}>{json(e.data ?? {})}</Text>
                  </Tooltip></Table.Td>
                  <Table.Td w={130}><Tooltip label={fmtDateTime(e.at)}><Text size="xs" c="dimmed">{fmtAgo(e.at)}</Text></Tooltip></Table.Td>
                </Table.Tr>
              ))}
            </Table.Tbody>
          </Table>
        )}
      </Stack>
      <Text size="xs" c="dimmed">
        A rule is an expression over these: <span className="mono">states["me.location"].place == "home" ? "home" : nil</span>,{' '}
        <span className="mono">ago(events["evt.x.y.z"].at) &lt; minutes(30)</span>, <span className="mono">hour()</span>,{' '}
        <span className="mono">weekday()</span>, <span className="mono">clock(t)</span> (a time in the operator&apos;s zone); nil leaves the field unset. Click a name to copy it.
      </Text>
    </Stack>
  )
}
