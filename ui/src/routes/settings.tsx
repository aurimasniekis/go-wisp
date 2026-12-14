import { Stack } from '@mantine/core'
import { createFileRoute } from '@tanstack/react-router'
import { PageHeader } from '@/components/PageHeader'
import { SettingsDoc } from '@/components/SettingsDoc'
import { SETTINGS } from '@/lib/kinds'

export const Route = createFileRoute('/settings')({ component: Settings })

function Settings() {
  return (
    <>
      <PageHeader title="Settings" description="The three settings documents: front, brain and conversations." hub="configuration" />
      <Stack gap="md">
        {SETTINGS.map((s) => <SettingsDoc key={s.id} id={s.id} />)}
      </Stack>
    </>
  )
}
