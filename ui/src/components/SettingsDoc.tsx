import { Badge, Card, Group, Skeleton, Stack, Text, Title } from '@mantine/core'
import { useResources } from '@/api/queries'
import { fmtAgo } from '@/lib/format'
import { formOf } from '@/lib/forms'
import { SETTINGS, type SettingsId } from '@/lib/kinds'
import { DocEditor } from './DocEditor'
import { ErrorAlert } from './ErrorAlert'

/** One settings document (kind settings), edited in place. */
export function SettingsDoc({ id, heading = true }: { id: SettingsId; heading?: boolean }) {
  const q = useResources('settings')
  const meta = SETTINGS.find((s) => s.id === id)!
  const r = q.data?.find((x) => x.id === id)
  return (
    <Card>
      <Stack gap="sm">
        {heading && (
          <Group justify="space-between" align="flex-start">
            <Stack gap={2}>
              <Title order={5}>{meta.title} <Text span c="dimmed" className="mono" size="sm">settings/{id}</Text></Title>
              <Text size="sm" c="dimmed">{meta.description}</Text>
            </Stack>
            {r && <Badge variant="default">rev {r.revision} · {fmtAgo(r.updated_at)}</Badge>}
          </Group>
        )}
        <ErrorAlert error={q.error} />
        {q.isPending && <Skeleton h={200} />}
        {r && <DocEditor key={`${r.id}`} kind="settings" form={formOf('settings', id)} noun="settings" base={r} latest={r} />}
        {q.data && !r && <Text size="sm" c="dimmed">There is no settings/{id} document.</Text>}
      </Stack>
    </Card>
  )
}
