import { Alert, Badge, Button, Card, Grid, Group, Stack, Text, Textarea, TextInput, Title, UnstyledButton } from '@mantine/core'
import { IconPencil, IconPin, IconPlus, IconTrash } from '@tabler/icons-react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { useId, useState } from 'react'
import { api, unwrap, type Schemas } from '@/api/client'
import { CodeView } from '@/components/CodeView'
import { ConfirmModal } from '@/components/ConfirmModal'
import { ErrorAlert } from '@/components/ErrorAlert'
import { SaveLock, useDropWaiting } from '@/components/SaveLock'
import { memoryKey, NEW_NOTE, noteKey } from './keys'
import classes from './Memory.module.css'

type Note = Schemas['MemoryNote']

/** Notes by their top folder ("people", "places"), folders in order, notes by name. */
export function groupNotes(notes: Note[]): [string, Note[]][] {
  const groups = new Map<string, Note[]>()
  for (const n of notes) {
    const i = n.path.indexOf('/')
    const g = i < 0 ? '' : n.path.slice(0, i)
    groups.set(g, [...(groups.get(g) ?? []), n])
  }
  return [...groups.entries()]
    .sort(([a], [b]) => (a === '' ? 1 : b === '' ? -1 : a.localeCompare(b)))
    .map(([g, ns]) => [g, ns.sort((a, b) => (a.name || a.path).localeCompare(b.name || b.path))])
}

export function NotesTab({ operator, view, note, onNote }: {
  operator: string
  view: Schemas['MemoryView']
  note?: string
  onNote: (path: string | undefined) => void
}) {
  const [creating, setCreating] = useState(false)
  const problems = view.problems ?? []
  return (
    <Grid gap="lg">
      <Grid.Col span={{ base: 12, md: 4 }}>
        <Stack gap="sm">
          <Group justify="space-between">
            <Text size="sm" c="dimmed">{view.notes.length === 0 ? 'Nothing remembered yet.' : `${view.notes.length} note${view.notes.length === 1 ? '' : 's'}`}</Text>
            <Button size="xs" variant="light" leftSection={<IconPlus size={14} />} onClick={() => { setCreating(true); onNote(undefined) }}>New note</Button>
          </Group>
          {problems.length > 0 && (
            <Alert color="yellow" p="xs" title={`${problems.length} problem${problems.length === 1 ? '' : 's'}`}>
              <Stack gap={2}>
                {problems.map((p, i) => <Text key={i} size="xs"><code>{p.path}</code>: {p.kind}{p.detail ? ` (${p.detail})` : ''}</Text>)}
              </Stack>
            </Alert>
          )}
          {groupNotes(view.notes).map(([group, notes]) => (
            <Stack key={group} gap={2}>
              <Text size="xs" fw={600} tt="uppercase" c="dimmed">{group || 'Other'}</Text>
              {notes.map((n) => (
                <UnstyledButton key={n.path} className={classes.note} data-active={n.path === note && !creating || undefined}
                  onClick={() => { setCreating(false); onNote(n.path) }}>
                  <Group gap={6} wrap="nowrap">
                    <Text size="sm" fw={500} truncate>{n.name || n.path}</Text>
                    {n.pinned && <IconPin size={12} aria-label="pinned" />}
                    {n.conflict && <Badge size="xs" color="red" variant="light">conflict</Badge>}
                  </Group>
                  {n.description && <Text size="xs" c="dimmed" lineClamp={2}>{n.description}</Text>}
                </UnstyledButton>
              ))}
            </Stack>
          ))}
        </Stack>
      </Grid.Col>
      <Grid.Col span={{ base: 12, md: 8 }}>
        {creating
          ? <NoteEditor operator={operator} onDone={(path) => { setCreating(false); onNote(path) }} />
          : note
            ? <NoteView key={note} operator={operator} path={note} meta={view.notes.find((n) => n.path === note)} onGone={() => onNote(undefined)} />
            : <Text size="sm" c="dimmed" ta="center" py="xl">Pick a note to read it.</Text>}
      </Grid.Col>
    </Grid>
  )
}

function NoteView({ operator, path, meta, onGone }: { operator: string; path: string; meta?: Note; onGone: () => void }) {
  const qc = useQueryClient()
  const [editing, setEditing] = useState(false)
  const [deleting, setDeleting] = useState(false)
  const note = useQuery({
    queryKey: noteKey(operator, path),
    queryFn: async ({ signal }) => unwrap(await api.GET('/memory/{operator}/note', { params: { path: { operator }, query: { path } }, signal })),
  })
  const del = useMutation({
    mutationFn: async (base?: string) => unwrap(await api.POST('/memory/{operator}/note', { params: { path: { operator } }, body: { path, delete: true, base } })),
    onSuccess: () => setDeleting(false),
    onSettled: () => qc.invalidateQueries({ queryKey: memoryKey(operator) }),
  })
  if (editing && note.data) {
    return <NoteEditor operator={operator} path={path} text={note.data.text} base={note.data.revision} onDone={() => setEditing(false)} />
  }
  return (
    <Card withBorder padding="md">
      <Group justify="space-between" align="flex-start" mb="sm" wrap="nowrap">
        <div>
          <Title order={4}>{meta?.name || path}</Title>
          {meta?.description && <Text size="sm" c="dimmed">{meta.description}</Text>}
          <Group gap={6} mt={6}>
            <Badge size="xs" variant="light" color="gray">{path}</Badge>
            {meta?.type && <Badge size="xs" variant="light">{meta.type}</Badge>}
            {meta?.pinned && <Badge size="xs" variant="light" color="teal" leftSection={<IconPin size={10} />}>pinned: yours, dreams leave it alone</Badge>}
            {(meta?.tags ?? []).map((t) => <Badge key={t} size="xs" variant="outline" color="gray">{t}</Badge>)}
          </Group>
        </div>
        <Group gap="xs" wrap="nowrap">
          <Button size="xs" variant="default" leftSection={<IconPencil size={14} />} disabled={!note.data} onClick={() => setEditing(true)}>Edit</Button>
          <Button size="xs" variant="subtle" color="red" leftSection={<IconTrash size={14} />} onClick={() => setDeleting(true)}>Delete</Button>
        </Group>
      </Group>
      <ErrorAlert error={note.error ?? del.error} />
      {note.data && <CodeView code={note.data.text} lang="markdown" mah={560} label={`The note ${path}`} />}
      <ConfirmModal opened={deleting} onClose={() => setDeleting(false)} title="Delete this note?" confirmLabel="Delete" color="red"
        loading={del.isPending} onConfirm={() => del.mutate(note.data?.revision, { onSuccess: onGone })}>
        <Text size="sm">The assistant forgets what <b>{meta?.name || path}</b> says. The history keeps it, so it can be undone; a later dream may learn it again from what was said.</Text>
      </ConfirmModal>
    </Card>
  )
}

function NoteEditor({ operator, path, text, base, onDone }: { operator: string; path?: string; text?: string; base?: string; onDone: (path?: string) => void }) {
  const qc = useQueryClient()
  const [p, setP] = useState(path ?? '')
  const [t, setT] = useState(text ?? NEW_NOTE)
  const pathError = p !== '' && !/^[a-z0-9][a-z0-9._/-]*\.md$/.test(p) ? 'A path like people/ona.md: lower case, ending in .md' : undefined
  const saveKey = [useId()]
  const dropWaiting = useDropWaiting(saveKey)
  const save = useMutation({
    mutationKey: saveKey,
    mutationFn: async (body: { path: string; text: string; base?: string }) => unwrap(await api.POST('/memory/{operator}/note', { params: { path: { operator } }, body })),
    onSettled: () => qc.invalidateQueries({ queryKey: memoryKey(operator) }),
  })
  return (
    <Card withBorder padding="md">
      <Stack gap="sm">
        <Title order={4}>{path ? `Edit ${path}` : 'New note'}</Title>
        <SaveLock save={save} mutationKey={saveKey}>
          {!path && <TextInput label="Path" placeholder="people/ona.md" value={p} onChange={(e) => setP(e.currentTarget.value.trim())} error={pathError} />}
          <Textarea label="Note" description="Frontmatter (name, description, type, tags, pinned) then the text. Pinned notes are shown whole to the assistant and never changed by a dream."
            value={t} onChange={(e) => setT(e.currentTarget.value)} autosize minRows={10} maxRows={30} classNames={{ input: classes.mono }} />
        </SaveLock>
        <ErrorAlert error={save.error} title="Not saved" />
        <Group justify="flex-end" gap="xs">
          <Button variant="default" onClick={() => { dropWaiting(); onDone(path) }}>Cancel</Button>
          <Button loading={save.isPending} disabled={!p || !!pathError || t.trim() === ''} onClick={() => save.mutate({ path: p, text: t, base }, { onSuccess: (_, body) => onDone(body.path) })}>Save</Button>
        </Group>
      </Stack>
    </Card>
  )
}
