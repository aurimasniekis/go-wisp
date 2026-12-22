import { Fieldset, Stack, Text, type StackProps } from '@mantine/core'
import type { ReactNode } from 'react'

/**
 * A form's fields, locked while what it sent is under way: success replaces or closes them, so anything typed meanwhile
 * would be lost or look sent.
 */
export function SaveLock({ save, gap = 'sm', children }: { save: { isPending: boolean }; gap?: StackProps['gap']; children: ReactNode }) {
  return (
    <>
      <Fieldset variant="unstyled" disabled={save.isPending} style={{ minInlineSize: 0 }}>
        <Stack gap={gap}>{children}</Stack>
      </Fieldset>
      {save.isPending && <Text size="xs" c="dimmed">The fields are locked until the answer comes.</Text>}
    </>
  )
}
