import { ActionIcon, Alert, Badge, Button, CloseButton, FileButton, Group, Loader, Modal, PasswordInput, Stack, Text, TextInput, Tooltip } from '@mantine/core'
import { IconFileUpload, IconKey, IconLock, IconPencil, IconPlus, IconTrash } from '@tabler/icons-react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { createFileRoute } from '@tanstack/react-router'
import { useId, useState } from 'react'
import { api, check, ifMatch, unwrap, type Secret } from '@/api/client'
import { keys } from '@/api/keys'
import { useSecrets, useSystem } from '@/api/queries'
import { ConfirmModal } from '@/components/ConfirmModal'
import { DataTable, type ColumnDef } from '@/components/DataTable'
import { ErrorAlert } from '@/components/ErrorAlert'
import { PageHeader } from '@/components/PageHeader'
import { ProblemAlert } from '@/components/ProblemAlert'
import { SaveLock, useDropWaiting } from '@/components/SaveLock'
import { fmtAgo, fmtDateTime } from '@/lib/format'
import { notifyOk } from '@/lib/notify'

export const Route = createFileRoute('/secrets')({ component: Secrets })

/** A secret's name is an environment variable's: MCP server definitions refer to it as ${NAME}. */
const SECRET_NAME = /^[A-Za-z_][A-Za-z0-9_]{0,127}$/

type Dialog = { mode: 'new' } | { mode: 'edit'; secret: Secret } | { mode: 'delete'; secret: Secret } | null

function Secrets() {
  const sys = useSystem()
  const q = useSecrets()
  const [dialog, setDialog] = useState<Dialog>(null)
  const off = sys.data && !sys.data.secrets

  const columns: ColumnDef<Secret>[] = [
    { header: 'Name', accessorKey: 'name', cell: (c) => <Text className="mono" size="sm">{c.getValue<string>()}</Text> },
    { header: 'Description', accessorKey: 'description', cell: (c) => <Text size="sm" c={c.getValue() ? undefined : 'dimmed'}>{c.getValue<string>() || '—'}</Text> },
    {
      header: 'Version', accessorKey: 'version', size: 80,
      cell: (c) => c.row.original.source === 'file'
        ? <Tooltip label="A file in the deployment's secrets folder: change it there"><Badge variant="light" color="mcp">file</Badge></Tooltip>
        : <Badge variant="default">v{c.getValue<number>()}</Badge>,
    },
    {
      header: 'Rotated', accessorKey: 'rotated_at', size: 150,
      cell: (c) => c.row.original.source === 'file'
        ? <Text size="xs" c="dimmed">—</Text>
        : <Tooltip label={fmtDateTime(c.getValue<string>())}><Text size="xs" c="dimmed">{fmtAgo(c.getValue<string>())}</Text></Tooltip>,
    },
    { header: 'Changed by', accessorKey: 'updated_by', size: 110, cell: (c) => <Text size="xs" c="dimmed">{c.getValue<string>() || '—'}</Text> },
    {
      id: 'actions', header: '', size: 80, enableSorting: false,
      cell: (c) => c.row.original.source === 'file' ? null : (
        <Group gap={2} wrap="nowrap" justify="flex-end">
          <Tooltip label="Edit or rotate">
            <ActionIcon aria-label={`Edit or rotate ${c.row.original.name}`} onClick={() => setDialog({ mode: 'edit', secret: c.row.original })}><IconPencil size={14} /></ActionIcon>
          </Tooltip>
          <Tooltip label="Delete">
            <ActionIcon color="urgent" aria-label={`Delete ${c.row.original.name}`} onClick={() => setDialog({ mode: 'delete', secret: c.row.original })}><IconTrash size={14} /></ActionIcon>
          </Tooltip>
        </Group>
      ),
    },
  ]

  return (
    <>
      <PageHeader title="Secrets" description="Sealed values for ${NAME} references (MCP servers, Pulse, the brain's credential), write-only: never shown again. A name with no stored value is read from the deployment's secrets folder (--secrets-dir; shown as file, read-only here), then from the environment."
        hub="access" actions={<Button leftSection={<IconPlus size={14} />} disabled={!!off} onClick={() => setDialog({ mode: 'new' })}>New secret</Button>} />
      {off && (
        <Alert color="time" icon={<IconLock size={16} />} title="Secrets are off" mb="md">
          The server has no key-encryption key, so it cannot seal values. Start <Text span className="mono">wisp serve</Text> with
          {' '}<Text span className="mono">WISP_KEK_FILE</Text> (a file, mode 0400, kept outside the data directory) or <Text span className="mono">WISP_KEK</Text>;
          {' '}<Text span className="mono">--dev</Text> creates one next to the database. Until then MCP servers read their values from the environment.
        </Alert>
      )}
      <ErrorAlert error={q.error ?? sys.error} />
      <DataTable view="secrets" data={q.data ?? []} columns={columns} caption="Secrets" getRowId={(s) => s.name} defaultSort={[{ id: 'name', desc: false }]}
        empty={q.isPending ? 'Loading…' : off ? 'Secrets are off.' : 'No secrets yet.'} filterLabel="Filter secrets" />
      <SecretDialog key={dialog?.mode === 'edit' ? dialog.secret.name : dialog?.mode ?? 'closed'} dialog={dialog?.mode === 'delete' ? null : dialog}
        onClose={() => setDialog(null)} />
      {dialog?.mode === 'delete' && <DeleteSecret secret={dialog.secret} onClose={() => setDialog(null)} />}
    </>
  )
}

/** Create a secret, or change one's description and (optionally) rotate its value. The value never leaves this form. */
function SecretDialog({ dialog, onClose }: { dialog: Exclude<Dialog, { mode: 'delete' }>; onClose: () => void }) {
  const qc = useQueryClient()
  const editing = dialog?.mode === 'edit' ? dialog.secret : undefined
  const [name, setName] = useState(editing?.name ?? '')
  const [description, setDescription] = useState(editing?.description ?? '')
  const [value, setValue] = useState('')
  // A value read from a file (a .creds file, a key): kept as it is, line breaks and all, which a one-line input can't.
  const [file, setFile] = useState<string | null>(null)
  // While a picked file is read the value is not yet the file's, so nothing can be saved.
  const [reading, setReading] = useState<string | null>(null)
  const [readError, setReadError] = useState<string | null>(null)
  const load = async (f: File | null) => {
    if (!f) return
    setReadError(null)
    setReading(f.name)
    try {
      const content = await f.text()
      // An empty value keeps the stored one, so an empty file must not look taken.
      if (!content) {
        setReadError(`${f.name} is empty: nothing was loaded`)
        return
      }
      setValue(content)
      setFile(f.name)
    } catch (err) {
      setReadError(`Could not read ${f.name}: ${(err as Error).message}`)
    } finally {
      setReading(null)
    }
  }
  const forget = () => {
    setValue('')
    setFile(null)
  }
  const nameError = name && !SECRET_NAME.test(name) ? 'An environment variable name: letters, digits and _' : undefined

  // The form is passed with the submit: mutationFn is replaced only in an effect, after a file's value shows.
  const saveKey = [useId()]
  const dropWaiting = useDropWaiting(saveKey)
  const save = useMutation({
    mutationKey: saveKey,
    // The variables hold the value, so the mutation cache drops them soon after the dialog is gone (the default is 5 minutes).
    gcTime: 1_000,
    mutationFn: async ({ name, description, value }: { name: string; description: string; value: string }) => {
      const res = await api.PUT('/secrets/{name}', {
        params: { path: { name }, header: editing ? { 'If-Match': ifMatch(editing.revision) } : {} },
        // An empty value field on an edit keeps the stored value.
        body: { description, ...(value ? { value } : {}) },
      })
      return unwrap(res)
    },
    onSuccess: (s, { value }) => {
      setValue('')
      notifyOk(editing ? (value ? `Rotated ${s.name} to v${s.version}` : `Saved ${s.name}`) : `Created ${s.name}`)
      void qc.invalidateQueries({ queryKey: keys.secrets })
    },
  })
  const close = () => {
    dropWaiting()
    forget()
    onClose()
  }
  const ok = !reading && (editing ? true : !!name && !nameError && !!value)

  return (
    <Modal opened={dialog !== null} onClose={close} title={editing ? <>Secret <Text span className="mono" fw={600}>{editing.name}</Text></> : 'New secret'}>
      <form onSubmit={(e) => { e.preventDefault(); if (ok) save.mutate({ name, description, value }, { onSuccess: onClose }) }}>
        <Stack gap="sm">
          <SaveLock save={save} mutationKey={saveKey}>
            {!editing && (
              <TextInput label="Name" required className="mono" value={name} error={nameError} autoFocus autoComplete="off"
                description="Refer to it as ${NAME} in an MCP server's definition." onChange={(e) => setName(e.currentTarget.value)} />
            )}
            <TextInput label="Description" value={description} maxLength={500} onChange={(e) => setDescription(e.currentTarget.value)} />
            {reading ? (
              <Stack gap={2}>
                <Text size="sm" fw={500}>{editing ? 'New value' : 'Value'}</Text>
                <Group gap="xs" wrap="nowrap" role="status">
                  <Loader size={14} />
                  <Text size="sm">Reading {reading}…</Text>
                </Group>
              </Stack>
            ) : file ? (
              <Stack gap={2}>
                <Text size="sm" fw={500}>{editing ? 'New value' : 'Value'}</Text>
                <Group gap="xs" wrap="nowrap">
                  <IconFileUpload size={14} />
                  <Text size="sm" style={{ flex: 1 }}>From {file}: {value.length} characters, {value.split('\n').length} lines</Text>
                  <CloseButton size="sm" aria-label="Clear the value" onClick={forget} />
                </Group>
                <Text size="xs" c="dimmed">Kept exactly as the file has it. Sealed on the server and never shown again.</Text>
              </Stack>
            ) : (
              <Stack gap={4}>
                <PasswordInput label={editing ? 'New value' : 'Value'} required={!editing} value={value} leftSection={<IconKey size={14} />}
                  autoComplete="new-password" spellCheck={false} onChange={(e) => setValue(e.currentTarget.value)}
                  onPaste={(e) => {
                    // A one-line field drops line breaks, which a .creds or a key needs: keep the text as pasted.
                    const text = e.clipboardData.getData('text')
                    if (text.includes('\n')) {
                      e.preventDefault()
                      setReadError(null)
                      setValue(text)
                      setFile('the clipboard')
                    }
                  }} />
                {readError && <Text size="xs" c="urgent.5" role="alert">{readError}</Text>}
                <Group gap="xs" justify="space-between" align="flex-start" wrap="nowrap">
                  <Text size="xs" c="dimmed">
                    {editing ? `Leave empty to keep version ${editing.version}; a new value rotates it.` : 'Sealed on the server and never shown again.'}
                  </Text>
                  <FileButton onChange={(f) => void load(f)}>
                    {(props) => <Button {...props} variant="subtle" size="compact-xs" leftSection={<IconFileUpload size={12} />} style={{ flexShrink: 0 }}>Load from file</Button>}
                  </FileButton>
                </Group>
              </Stack>
            )}
          </SaveLock>
          <ProblemAlert error={save.error} onReload={editing ? close : undefined} />
          <Group justify="flex-end" gap="xs">
            <Button variant="default" onClick={close}>Cancel</Button>
            <Button type="submit" loading={save.isPending} disabled={!ok}>{editing ? (value ? 'Rotate and save' : 'Save') : 'Create'}</Button>
          </Group>
        </Stack>
      </form>
    </Modal>
  )
}

function DeleteSecret({ secret, onClose }: { secret: Secret; onClose: () => void }) {
  const qc = useQueryClient()
  const del = useMutation({
    mutationFn: async () => check(await api.DELETE('/secrets/{name}', { params: { path: { name: secret.name }, header: { 'If-Match': ifMatch(secret.revision) } } })),
    onSuccess: () => {
      notifyOk(`Deleted ${secret.name}`)
      void qc.invalidateQueries({ queryKey: keys.secrets })
    },
  })
  return (
    <ConfirmModal opened onClose={onClose} title={<>Delete <Text span className="mono" fw={600}>{secret.name}</Text>?</>} confirmLabel="Delete" color="urgent"
      loading={del.isPending} onConfirm={() => del.mutate(undefined, { onSuccess: onClose })}>
      <Text size="sm">Anything that refers to ${'{'}{secret.name}{'}'} will look for it in the process environment instead, and stop if it is not there.</Text>
      <ProblemAlert error={del.error} />
    </ConfirmModal>
  )
}
