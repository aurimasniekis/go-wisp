import { Card, Stack, Text, ThemeIcon } from '@mantine/core'
import { IconHammer } from '@tabler/icons-react'
import type { ReactNode } from 'react'
import type { HubKey } from '@/lib/nav'
import { PageHeader } from './PageHeader'

/**
 * A page whose API is not built yet (docs/console.md, "Order of work"): its header and tabs, and a card that says what
 * it will show.
 */
export function Placeholder({ title, description, hub, children }: { title: ReactNode; description?: ReactNode; hub?: HubKey; children: ReactNode }) {
  return (
    <>
      <PageHeader title={title} description={description} hub={hub} />
      <Card>
        <Stack gap="xs" align="center" py="xl" maw={560} mx="auto" ta="center">
          <ThemeIcon variant="light" size="lg" radius="md" aria-hidden>
            <IconHammer size={18} />
          </ThemeIcon>
          <Text fw={600}>Not built yet</Text>
          <Text size="sm" c="dimmed">{children}</Text>
        </Stack>
      </Card>
    </>
  )
}
