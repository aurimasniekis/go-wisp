import { Alert, Button, CopyButton, Group, SimpleGrid, Text } from '@mantine/core'

/** Recovery codes, shown this once. */
export function RecoveryCodes({ codes, onDone }: { codes: string[]; onDone: () => void }) {
  return (
    <Alert color="time" title="Save your recovery codes">
      <Text size="sm" mb="xs">Each signs you in once without the authenticator app. They are shown only now: keep them somewhere safe.</Text>
      <SimpleGrid cols={2} spacing={4} mb="sm" aria-label="Recovery codes">
        {codes.map((c) => (
          <Text key={c} ff="monospace" size="sm">{c}</Text>
        ))}
      </SimpleGrid>
      <Group gap="xs">
        <CopyButton value={codes.join('\n')}>
          {({ copied, copy }) => <Button size="xs" variant="default" onClick={copy}>{copied ? 'Copied' : 'Copy'}</Button>}
        </CopyButton>
        <Button size="xs" onClick={onDone}>I saved them</Button>
      </Group>
    </Alert>
  )
}
