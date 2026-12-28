import { Alert, Badge, Button, Card, Group, Select, Skeleton, Stack, Text, Textarea, TextInput, Title, Tooltip } from '@mantine/core'
import { IconArrowBackUp, IconDeviceFloppy, IconFilePlus, IconRefresh, IconSend, IconTrash } from '@tabler/icons-react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { createFileRoute } from '@tanstack/react-router'
import { useState } from 'react'
import { api, check, ifMatch, unwrap, type Prompt, type PromptVersion } from '@/api/client'
import { keys } from '@/api/keys'
import { usePrompt, usePromptDiff } from '@/api/queries'
import { AnchorLink } from '@/components/AnchorLink'
import { ConfirmModal } from '@/components/ConfirmModal'
import { DataTable, type ColumnDef } from '@/components/DataTable'
import { ErrorAlert } from '@/components/ErrorAlert'
import { PageHeader } from '@/components/PageHeader'
import { ProblemAlert } from '@/components/ProblemAlert'
import { PromptDiff } from '@/components/PromptDiff'
import { SaveLock } from '@/components/SaveLock'
import { fmtAgo, fmtDateTime } from '@/lib/format'
import { notifyOk } from '@/lib/notify'
import { useUnsaved } from '@/lib/unsaved'

export const Route = createFileRoute('/prompts/$promptId')({ component: PromptPage })

const vLabel = (v: PromptVersion) => (v.state === 'draft' ? 'Draft' : `v${v.number}`)

function PromptPage() {
  const { promptId } = Route.useParams()
  const q = usePrompt(promptId)
  const p = q.data
  const [compare, setCompare] = useState<{ from: string | null; to: string | null }>({ from: null, to: null })

  return (
    <>
      <PageHeader hub="configuration"
        title={<Group gap="xs">{p?.name ?? 'Prompt'} <Text span c="dimmed" className="mono" size="sm">{promptId}</Text>{p?.latest && <Badge>v{p.latest.number}</Badge>}</Group>}
        description={p?.description ?? <AnchorLink to="/prompts" size="sm">All prompts</AnchorLink>} />
      <ErrorAlert error={q.error} />
      {q.isPending && <Skeleton h={300} />}
      {p && (
        <Stack gap="md">
          <DraftCard key={`${p.id}:${p.draft?.id ?? 'none'}`} prompt={p} />
          <Versions key={p.id} prompt={p} onCompare={(from, to) => setCompare({ from, to })} />
          <DiffCard prompt={p} from={compare.from} to={compare.to} onChange={setCompare} />
        </Stack>
      )}
    </>
  )
}

/** go-spaceman's draft card: edit, save with the draft's revision, discard, publish. */
function DraftCard({ prompt }: { prompt: Prompt }) {
  const qc = useQueryClient()
  const draft = prompt.draft
  const [base, setBase] = useState(draft)
  const [body, setBody] = useState(draft?.body ?? '')
  const [notes, setNotes] = useState(draft?.notes ?? '')
  const [confirm, setConfirm] = useState<'publish' | 'discard' | null>(null)
  const dirty = !!base && (body !== base.body || notes !== (base.notes ?? ''))
  useUnsaved(dirty)
  const stale = !!base && !!draft && draft.revision !== base.revision
  const invalidate = () => qc.invalidateQueries({ queryKey: keys.prompt(prompt.id) }).then(() => qc.invalidateQueries({ queryKey: keys.prompts }))
  const id = prompt.id

  const reload = () => {
    if (!draft) return
    setBase(draft)
    setBody(draft.body)
    setNotes(draft.notes ?? '')
    save.reset()
  }

  const start = useMutation({
    mutationFn: async () => unwrap(await api.PUT('/prompts/{id}/draft', { params: { path: { id } }, body: { body: prompt.latest?.body ?? '', notes: '' } })),
    onSuccess: () => void invalidate(),
  })
  const save = useMutation({
    mutationFn: async ({ revision, ...draft }: { revision: number; body: string; notes: string }) =>
      unwrap(await api.PUT('/prompts/{id}/draft', { params: { path: { id }, header: { 'If-Match': ifMatch(revision) } }, body: draft })),
    onSuccess: (v) => {
      setBase(v)
      notifyOk('Draft saved')
      void invalidate()
    },
  })
  const discard = useMutation({
    mutationFn: async (revision: number) => check(await api.DELETE('/prompts/{id}/draft', { params: { path: { id }, header: { 'If-Match': ifMatch(revision) } } })),
    onSuccess: () => {
      closeFor('discard')
      notifyOk('Draft discarded')
      void invalidate()
    },
    onError: () => closeFor('discard'),
  })
  const publish = useMutation({
    mutationFn: async (revision: number) => unwrap(await api.POST('/prompts/{id}/publish', { params: { path: { id }, header: { 'If-Match': ifMatch(revision) } } })),
    onSuccess: (v) => {
      closeFor('publish')
      notifyOk(`Published v${v.number}; sessions pick it up when they start again`)
      void invalidate()
    },
    onError: () => closeFor('publish'),
  })
  // The dialog may be the other one by the time the answer comes.
  const closeFor = (which: 'discard' | 'publish') => setConfirm((c) => (c === which ? null : c))
  const preview = usePromptDiff(id, confirm === 'publish' ? prompt.latest?.id ?? null : null, confirm === 'publish' ? base?.id ?? null : null)

  if (!base) {
    return (
      <Card>
        <Group justify="space-between">
          <Stack gap={2}>
            <Title order={5}>No draft</Title>
            <Text size="sm" c="dimmed">Changes go through a draft: start one from {prompt.latest ? `v${prompt.latest.number}` : 'an empty text'}, edit, then publish.</Text>
          </Stack>
          <Button leftSection={<IconFilePlus size={14} />} loading={start.isPending} onClick={() => start.mutate()}>Start a draft</Button>
        </Group>
        <ProblemAlert error={start.error} />
      </Card>
    )
  }

  return (
    <Card>
      <Stack gap="sm">
        <Group justify="space-between">
          <Group gap="xs">
            <Title order={5}>Draft</Title>
            <Badge color="time">rev {base.revision}</Badge>
            <Text size="xs" c="dimmed">{base.created_by ? `${base.created_by}, ` : ''}{fmtAgo(base.created_at)}</Text>
            {dirty && <Badge color="indigo" variant="dot">unsaved</Badge>}
          </Group>
          <Group gap="xs">
            <Button variant="subtle" color="urgent" leftSection={<IconTrash size={14} />} onClick={() => setConfirm('discard')}>Discard</Button>
            <Button variant="default" leftSection={<IconDeviceFloppy size={14} />} disabled={!dirty} loading={save.isPending} onClick={() => save.mutate({ revision: base.revision, body, notes })}>Save draft</Button>
            <Tooltip label="Save the draft first" disabled={!dirty}>
              <Button leftSection={<IconSend size={14} />} disabled={dirty || stale} onClick={() => setConfirm('publish')}>Publish…</Button>
            </Tooltip>
          </Group>
        </Group>
        <SaveLock save={save}>
          {stale && (
            <Alert color="time" title="The draft was saved elsewhere" icon={<IconRefresh size={16} />}>
              <Group justify="space-between" gap="xs">
                <Text size="sm">Revision {draft!.revision} is newer than the one you are editing. Saving now would be refused.</Text>
                <Button size="xs" variant="light" color="time" onClick={reload}>Load it</Button>
              </Group>
            </Alert>
          )}
          <Textarea aria-label="Draft text" className="mono" autosize minRows={14} maxRows={40} spellCheck={false} value={body}
            onChange={(e) => setBody(e.currentTarget.value)} styles={{ input: { fontSize: 'var(--mantine-font-size-xs)', lineHeight: 1.55 } }} />
          <TextInput label="Notes" placeholder="What changed and why (shown in the version history)" maxLength={2000} value={notes} onChange={(e) => setNotes(e.currentTarget.value)} />
        </SaveLock>
        <ProblemAlert error={save.error ?? discard.error ?? publish.error} onReload={draft ? reload : undefined} />
      </Stack>
      <ConfirmModal opened={confirm === 'discard'} onClose={() => setConfirm(null)} title="Discard the draft?" confirmLabel="Discard" color="urgent"
        loading={discard.isPending} onConfirm={() => discard.mutate(base.revision)}>
        <Text size="sm">The draft's text is deleted. Published versions stay as they are.</Text>
      </ConfirmModal>
      <ConfirmModal opened={confirm === 'publish'} onClose={() => setConfirm(null)} title={`Publish as v${(prompt.latest?.number ?? 0) + 1}?`} confirmLabel="Publish"
        loading={publish.isPending} onConfirm={() => publish.mutate(base.revision)}>
        <Text size="sm">Running sessions keep their prompt; new sessions start with this one.</Text>
        {prompt.latest && preview.data && <PromptDiff lines={preview.data.lines} />}
        <ErrorAlert error={preview.error} />
      </ConfirmModal>
    </Card>
  )
}

function Versions({ prompt, onCompare }: { prompt: Prompt; onCompare: (from: string, to: string) => void }) {
  const qc = useQueryClient()
  const [rollback, setRollback] = useState<PromptVersion | null>(null)
  const published = (prompt.versions ?? []).filter((v) => v.state !== 'draft')
  const versions = prompt.versions ?? []
  const roll = useMutation({
    mutationFn: async (v: PromptVersion) => unwrap(await api.POST('/prompts/{id}/rollback', { params: { path: { id: prompt.id } }, body: { version: v.id } })),
    onSuccess: (v, of) => {
      // The dialog may be for another version by now.
      setRollback((r) => (r?.id === of.id ? null : r))
      notifyOk(`Published v${v.number} with the earlier text`)
      void qc.invalidateQueries({ queryKey: keys.prompts })
    },
  })
  const prev = (v: PromptVersion) => published.find((x) => x.number < v.number)
  const columns: ColumnDef<PromptVersion>[] = [
    { header: 'Version', id: 'v', accessorFn: (v) => (v.state === 'draft' ? Infinity : v.number), size: 90,
      cell: (c) => <Badge color={c.row.original.state === 'draft' ? 'time' : c.row.original.id === prompt.latest?.id ? 'indigo' : 'gray'}>{vLabel(c.row.original)}</Badge> },
    { header: 'Published', id: 'at', accessorFn: (v) => v.published_at ?? v.created_at, size: 190,
      cell: (c) => <Tooltip label={fmtDateTime(c.getValue<string>())}><Text size="xs">{fmtAgo(c.getValue<string>())}{(c.row.original.published_by ?? c.row.original.created_by) ? ` by ${c.row.original.published_by ?? c.row.original.created_by}` : ''}</Text></Tooltip> },
    { header: 'Notes', accessorKey: 'notes', cell: (c) => <Text size="sm" lineClamp={2} c={c.getValue() ? undefined : 'dimmed'}>{c.getValue<string>() || '—'}</Text> },
    { header: 'SHA-256', accessorKey: 'sha256', size: 110, cell: (c) => <Text size="xs" className="mono" c="dimmed" title={c.getValue<string>()}>{c.getValue<string>().slice(0, 10)}</Text> },
    {
      id: 'actions', header: '', size: 220, enableSorting: false,
      cell: (c) => {
        const v = c.row.original
        const p = v.state === 'draft' ? prompt.latest : prev(v)
        return (
          <Group gap={4} justify="flex-end" wrap="nowrap">
            {p && <Button size="compact-xs" variant="subtle" onClick={() => onCompare(p.id, v.id)}>Diff with {vLabel(p)}</Button>}
            {v.state !== 'draft' && v.id !== prompt.latest?.id && (
              <Button size="compact-xs" variant="subtle" color="time" leftSection={<IconArrowBackUp size={12} />} onClick={() => setRollback(v)}>Roll back</Button>
            )}
          </Group>
        )
      },
    },
  ]
  return (
    <Card>
      <Title order={5} mb="sm">Versions</Title>
      <DataTable view={`prompt.versions`} data={versions} columns={columns} caption="Versions" getRowId={(v) => v.id} defaultSort={[{ id: 'v', desc: true }]}
        empty="No versions yet." />
      <ConfirmModal opened={!!rollback} onClose={() => { setRollback(null); roll.reset() }} title={rollback ? `Roll back to ${vLabel(rollback)}?` : ''} confirmLabel="Roll back" color="time"
        loading={roll.isPending} onConfirm={() => rollback && roll.mutate(rollback)}>
        <Text size="sm">Its text is published again as v{(prompt.latest?.number ?? 0) + 1}. The history stays; a draft, if any, is kept.</Text>
        <ProblemAlert error={roll.error} />
      </ConfirmModal>
    </Card>
  )
}

function DiffCard({ prompt, from, to, onChange }: { prompt: Prompt; from: string | null; to: string | null; onChange: (v: { from: string | null; to: string | null }) => void }) {
  const versions = prompt.versions ?? []
  const published = versions.filter((v) => v.state !== 'draft')
  // Defaults: the latest published version against the draft, or against the one before it.
  const dTo = to ?? (prompt.draft?.id ?? published[0]?.id ?? null)
  const dFrom = from ?? (prompt.draft ? published[0]?.id : published[1]?.id) ?? null
  const d = usePromptDiff(prompt.id, dFrom, dTo)
  const data = versions.map((v) => ({ value: v.id, label: `${vLabel(v)}${v.notes ? ` — ${v.notes.slice(0, 40)}` : ''}` }))
  if (versions.length < 2) return null
  return (
    <Card>
      <Group justify="space-between" mb="sm" align="flex-end">
        <Title order={5}>Compare</Title>
        <Group gap="xs" align="flex-end">
          <Select label="From" size="xs" w={220} data={data} value={dFrom} allowDeselect={false} onChange={(v) => onChange({ from: v, to: dTo })} />
          <Select label="To" size="xs" w={220} data={data} value={dTo} allowDeselect={false} onChange={(v) => onChange({ from: dFrom, to: v })} />
        </Group>
      </Group>
      <ErrorAlert error={d.error} />
      {d.isPending && dFrom && dTo && <Skeleton h={120} />}
      {d.data && <PromptDiff lines={d.data.lines} />}
    </Card>
  )
}
