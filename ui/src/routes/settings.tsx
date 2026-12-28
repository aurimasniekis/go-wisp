import { Tabs, Text } from '@mantine/core'
import { createFileRoute, useNavigate } from '@tanstack/react-router'
import { PageHeader } from '@/components/PageHeader'
import { SettingsDoc } from '@/components/SettingsDoc'
import { SETTINGS, type SettingsId } from '@/lib/kinds'

const isDoc = (v: unknown): v is SettingsId => SETTINGS.some((s) => s.id === v)

export const Route = createFileRoute('/settings')({
  // The open document is in the URL, so a link or a reload lands on it.
  validateSearch: (s: Record<string, unknown>): { doc?: SettingsId } => ({ doc: isDoc(s.doc) ? s.doc : undefined }),
  component: Settings,
})

function Settings() {
  const { doc = SETTINGS[0].id } = Route.useSearch()
  const navigate = useNavigate({ from: '/settings' })
  const meta = SETTINGS.find((s) => s.id === doc)!
  return (
    <>
      <PageHeader title="Settings" description="The settings documents: front, brain, conversations, memory, topics, Telegram, sign-in and voice." hub="configuration" />
      <Tabs value={doc} onChange={(v) => { if (isDoc(v)) void navigate({ search: { doc: v === SETTINGS[0].id ? undefined : v }, replace: true }) }}
        keepMounted={false}>
        <Tabs.List mb="md">
          {SETTINGS.map((s) => <Tabs.Tab key={s.id} value={s.id}>{s.title}</Tabs.Tab>)}
        </Tabs.List>
        <Text size="sm" c="dimmed" mb="sm">{meta.description}</Text>
        {SETTINGS.map((s) => (
          <Tabs.Panel key={s.id} value={s.id}>
            <SettingsDoc id={s.id} heading={false} />
          </Tabs.Panel>
        ))}
      </Tabs>
    </>
  )
}
