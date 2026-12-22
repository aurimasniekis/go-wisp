import { Alert, Button, Fieldset, Group, Stack, Text, type StackProps } from '@mantine/core'
import { useQueryClient, type MutationKey } from '@tanstack/react-query'
import type { ReactNode } from 'react'

/**
 * Takes a save that still waits for the network out of the queue, so it never goes out. One already on its way is left
 * alone.
 */
export function useDropWaiting(mutationKey: MutationKey): () => void {
  const cache = useQueryClient().getMutationCache()
  return () => cache.findAll({ mutationKey }).filter((m) => m.state.isPaused).forEach((m) => cache.remove(m))
}

/**
 * A form's fields, locked while what it sent is under way or waits for the network: success replaces or closes them, so
 * anything typed meanwhile would be lost or look sent. What waits can be given up, which keeps the text. The mutation
 * takes the content in its variables: a waiting one runs the newest mutationFn.
 */
export function SaveLock({ save, mutationKey, gap = 'sm', children }: {
  save: { isPending: boolean; isPaused: boolean; reset: () => void }
  mutationKey: MutationKey
  gap?: StackProps['gap']
  children: ReactNode
}) {
  const drop = useDropWaiting(mutationKey)
  return (
    <>
      <Fieldset variant="unstyled" disabled={save.isPending} style={{ minInlineSize: 0 }}>
        <Stack gap={gap}>{children}</Stack>
      </Fieldset>
      {save.isPaused ? (
        <Alert color="time" title="Waiting for the network">
          <Group justify="space-between" gap="xs">
            <Text size="sm">It goes out when the network is back. The fields are locked until then, so nothing typed is lost.</Text>
            <Button size="xs" variant="light" color="time" onClick={() => { drop(); save.reset() }}>Stop waiting and keep editing</Button>
          </Group>
        </Alert>
      ) : save.isPending && <Text size="xs" c="dimmed">The fields are locked until the answer comes.</Text>}
    </>
  )
}
