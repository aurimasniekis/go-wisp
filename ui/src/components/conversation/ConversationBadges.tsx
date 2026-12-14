import { Badge, Group } from '@mantine/core'
import { IconAlertTriangle, IconMessageStar } from '@tabler/icons-react'
import type { Conversation } from '@/api/client'

/** A conversation's state at a glance: open or ended, a call, the playground, problems and open feedback. */
export function ConversationBadges({ c }: { c: Omit<Conversation, 'feedback'> & { feedback?: number } }) {
  return (
    <Group gap={4} wrap="nowrap">
      {c.ended_at ? <Badge color="gray">ended</Badge> : <Badge color="location" variant="dot">open</Badge>}
      {c.live && <Badge color="time">call</Badge>}
      {c.playground && <Badge color="mcp">playground</Badge>}
      {c.summary.problems > 0 && <Badge color="urgent" leftSection={<IconAlertTriangle size={11} />}>{c.summary.problems}</Badge>}
      {!!c.feedback && <Badge color="time" leftSection={<IconMessageStar size={11} />}>{c.feedback}</Badge>}
    </Group>
  )
}
