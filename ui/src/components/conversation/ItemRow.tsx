import { ActionIcon, Badge, Box, Collapse, Group, Stack, Text, Tooltip } from '@mantine/core'
import { IconBraces, IconMessagePlus } from '@tabler/icons-react'
import { useEffect, useRef, useState, type ReactNode } from 'react'
import type { Item } from '@/api/client'
import { CodeView } from '@/components/CodeView'
import { prettyJSON } from '@/lib/highlight'
import { FeedbackThread } from '@/components/feedback/FeedbackThread'
import { fmtDateTime, fmtTime } from '@/lib/format'
import { useConversationView } from './context'
import classes from './Timeline.module.css'

/** The item's raw record, as stored. */
export function RawData({ item }: { item: Item }) {
  return <CodeView code={prettyJSON(item)} lang="json" label="Raw record" />
}

/**
 * One item in the timeline: its content (children), the time, buttons for feedback and the raw record, and the
 * feedback threads on it. It scrolls into view and is outlined when the page was opened on it.
 */
export function ItemRow({ item, children, compact }: { item: Item; children: ReactNode; compact?: boolean }) {
  const { threads, focus, comment } = useConversationView()
  const [raw, setRaw] = useState(false)
  const ref = useRef<HTMLDivElement>(null)
  const mine = threads.get(item.id) ?? []
  const focused = focus === item.id
  useEffect(() => {
    if (focused) ref.current?.scrollIntoView?.({ block: 'center' })
  }, [focused])

  return (
    <Box ref={ref} id={`item-${item.id}`} className={`${classes.item} ${focused ? classes.focus : ''}`} py={compact ? 2 : 4}>
      <Group gap="xs" align="flex-start" wrap="nowrap">
        <Box style={{ flex: 1, minWidth: 0 }}>{children}</Box>
        <Group gap={2} wrap="nowrap">
          {mine.length > 0 && <Badge size="xs" color="time" variant="light">{mine.length}</Badge>}
          <Tooltip label={fmtDateTime(item.ts)}><Text size="xs" c="dimmed" className={`mono ${classes.num}`}>{fmtTime(item.ts)}</Text></Tooltip>
          <Group gap={2} wrap="nowrap" className={raw ? undefined : classes.actions}>
            <Tooltip label="Feedback on this item">
              <ActionIcon size="sm" aria-label={`Feedback on ${item.type} ${item.id}`} onClick={() => comment(item.id)}><IconMessagePlus size={14} /></ActionIcon>
            </Tooltip>
            <Tooltip label={raw ? 'Hide the raw record' : 'Show the raw record'}>
              <ActionIcon size="sm" aria-label={`Raw record of ${item.type} ${item.id}`} aria-expanded={raw} onClick={() => setRaw((r) => !r)}><IconBraces size={14} /></ActionIcon>
            </Tooltip>
          </Group>
        </Group>
      </Group>
      <Collapse in={raw}>{raw && <Box mt={4}><RawData item={item} /></Box>}</Collapse>
      {mine.length > 0 && (
        <Stack gap={6} mt={6}>
          {mine.map((t) => <FeedbackThread key={t.id} thread={t} />)}
        </Stack>
      )}
    </Box>
  )
}
