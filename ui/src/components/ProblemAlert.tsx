import { Alert, Button, List, Stack, Text } from '@mantine/core'
import { IconAlertTriangle, IconRefresh } from '@tabler/icons-react'
import { problemKind, problemLines } from '@/lib/problem'
import { ErrorAlert } from './ErrorAlert'

/**
 * A failed write, said plainly: a validation problem lists each finding of the whole-setup check, and a conflict
 * (someone else saved first) offers to load the current version.
 */
export function ProblemAlert({ error, onReload, title }: { error: unknown; onReload?: () => void; title?: string }) {
  if (!error) return null
  const kind = problemKind(error)
  if (kind === 'conflict') {
    return (
      <Alert color="time" title="Changed by someone else" icon={<IconAlertTriangle size={16} />} my="sm" role="alert">
        <Stack gap="xs" align="flex-start">
          <Text size="sm">{problemLines(error).join(' ')}. Reload to get the current version; your edits here are replaced.</Text>
          {onReload && <Button size="xs" variant="light" color="time" leftSection={<IconRefresh size={14} />} onClick={onReload}>Reload</Button>}
        </Stack>
      </Alert>
    )
  }
  if (kind === 'invalid') {
    const lines = problemLines(error)
    return (
      <Alert color="urgent" title={title ?? 'Not saved: the setup would not be valid'} icon={<IconAlertTriangle size={16} />} my="sm" role="alert">
        {lines.length > 1 ? (
          <List size="sm" spacing={2}>
            {lines.map((l, i) => <List.Item key={i} className="mono">{l}</List.Item>)}
          </List>
        ) : <Text size="sm" className="mono">{lines[0]}</Text>}
      </Alert>
    )
  }
  return <ErrorAlert error={error} title={title} />
}
