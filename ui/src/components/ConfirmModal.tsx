import { Button, Group, Modal, Stack } from '@mantine/core'
import type { ReactNode } from 'react'

/** A yes/no dialog for actions that cannot be undone or that others will see (delete, publish, roll back). */
export function ConfirmModal({ opened, onClose, title, children, confirmLabel, color = 'indigo', loading, onConfirm }: {
  opened: boolean
  onClose: () => void
  title: ReactNode
  children: ReactNode
  confirmLabel: string
  color?: string
  loading?: boolean
  onConfirm: () => void
}) {
  return (
    <Modal opened={opened} onClose={onClose} title={title} centered>
      <Stack gap="md">
        {children}
        <Group justify="flex-end" gap="xs">
          {/* What is under way goes on: the button must not look as if it stopped it. */}
          <Button variant="default" onClick={onClose}>{loading ? 'Close' : 'Cancel'}</Button>
          <Button color={color} loading={loading} onClick={onConfirm} data-autofocus>{confirmLabel}</Button>
        </Group>
      </Stack>
    </Modal>
  )
}
