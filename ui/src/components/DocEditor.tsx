import { Alert, Button, Group, SegmentedControl, Stack, Text, TextInput } from '@mantine/core'
import { IconDeviceFloppy, IconRefresh, IconTrash } from '@tabler/icons-react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useState, type ReactNode } from 'react'
import { api, check, ifMatch, unwrap, type Resource } from '@/api/client'
import { keys } from '@/api/keys'
import { type FormField } from '@/lib/forms'
import { pretty } from '@/lib/kinds'
import { isConflict } from '@/lib/problem'
import { notifyOk } from '@/lib/notify'
import { ConfirmModal } from './ConfirmModal'
import { DocForm } from './DocForm'
import { JsonEditor, parseDoc } from './JsonEditor'
import { ProblemAlert } from './ProblemAlert'
import { SaveLock } from './SaveLock'
import { useUnsaved } from '@/lib/unsaved'

/**
 * Edits one configuration resource, as a form (when the kind has one) or as JSON; both change the same document. The revision it was opened at goes out as If-Match, so a change someone
 * else saved meanwhile is a conflict to reload, never overwritten; `latest` (the live list) tells it early. Without
 * `base` it creates a resource: the id is typed and `template` fills the document until it is edited.
 */
export function DocEditor({ kind, base, latest, template, noun, onSaved, onDeleted, allowDelete = false, form, idNote }: {
  kind: string
  /** The kind's form (lib/forms.ts); without one the document is edited as JSON only. */
  form?: FormField
  base?: Resource
  latest?: Resource
  template?: (id: string) => Record<string, unknown>
  noun: string
  onSaved?: (r: Resource) => void
  onDeleted?: () => void
  allowDelete?: boolean
  /** Shown under a new resource's id. */
  idNote?: (id: string) => ReactNode
}) {
  const qc = useQueryClient()
  const [opened, setOpened] = useState(base)
  const [id, setId] = useState(base?.id ?? '')
  const [text, setText] = useState(() => pretty(base ? base.doc : template?.('')))
  const [touched, setTouched] = useState(false)
  const [confirmDelete, setConfirmDelete] = useState(false)
  const [view, setView] = useState<'form' | 'json'>(form ? 'form' : 'json')
  const isNew = !opened
  const parsed = parseDoc(text)
  const dirty = isNew ? touched || id !== '' : text !== pretty(opened.doc)
  useUnsaved(dirty)
  const stale = !!opened && !!latest && latest.revision !== opened.revision

  const reload = () => {
    if (!latest) return
    setOpened(latest)
    setText(pretty(latest.doc))
    save.reset()
  }

  const save = useMutation({
    mutationFn: async ({ id, doc }: { id: string; doc: typeof parsed.doc }) => {
      const res = await api.PUT('/config/{kind}/{id}', {
        params: { path: { kind, id }, header: opened ? { 'If-Match': ifMatch(opened.revision) } : {} },
        body: { doc },
      })
      return unwrap(res)
    },
    onSuccess: (r) => {
      notifyOk(`${isNew ? 'Created' : 'Saved'} ${noun} ${r.id}`)
      setOpened(r)
      setText(pretty(r.doc))
      void qc.invalidateQueries({ queryKey: keys.config(kind) })
    },
    // Someone saved first: fetch their version, so "Load it" has it.
    onError: (e) => {
      if (isConflict(e)) void qc.invalidateQueries({ queryKey: keys.config(kind) })
    },
  })

  const del = useMutation({
    mutationFn: async (revision: number) => check(await api.DELETE('/config/{kind}/{id}', { params: { path: { kind, id }, header: { 'If-Match': ifMatch(revision) } } })),
    onSuccess: () => {
      notifyOk(`Deleted ${noun} ${id}`)
      setConfirmDelete(false)
      void qc.invalidateQueries({ queryKey: keys.config(kind) })
    },
    onError: () => setConfirmDelete(false),
  })

  const idError = isNew && id !== '' && !/^[A-Za-z0-9][A-Za-z0-9_.-]*$/.test(id) ? 'Letters, digits, _ . and -; start with a letter or digit' : undefined

  return (
    <Stack gap="sm">
      <SaveLock save={save}>
        {isNew && (
          <TextInput label="Id" required className="mono" value={id} error={idError} autoFocus
            description="Stays the same for the resource's life; other resources refer to it."
            onChange={(e) => {
              const v = e.currentTarget.value
              setId(v)
              if (!touched && template) setText(pretty(template(v)))
            }} />
        )}
        {isNew && !idError && idNote?.(id.trim())}
        {stale && (
          <Alert color="time" title="Changed since you opened it" icon={<IconRefresh size={16} />}>
            <Group justify="space-between" gap="xs">
              <Text size="sm">Revision {latest!.revision} was saved{latest!.updated_by ? ` by ${latest!.updated_by}` : ''}. Saving now would be refused.</Text>
              <Button size="xs" variant="light" color="time" onClick={reload}>Load it</Button>
            </Group>
          </Alert>
        )}
        {form && (
          <SegmentedControl size="xs" value={view} onChange={(v) => setView(v as 'form' | 'json')} style={{ alignSelf: 'flex-start' }}
            data={[{ value: 'form', label: 'Form' }, { value: 'json', label: 'JSON' }]} />
        )}
        {view === 'form' && form && parsed.doc && (
          <DocForm form={form} value={parsed.doc} onChange={(d) => { setText(pretty(d)); setTouched(true) }} />
        )}
        {view === 'form' && form && !parsed.doc && (
          <Alert color="urgent" title="The JSON is not valid">Fix it on the JSON tab to use the form: {parsed.error}</Alert>
        )}
        {view === 'json' && (
          <JsonEditor label="Document" value={text} onChange={(v) => { setText(v); setTouched(true) }} error={text.trim() && parsed.error ? parsed.error : undefined}
            description={opened ? `Revision ${opened.revision}. Every save is checked against the whole setup.` : 'Checked against the whole setup when created.'} />
        )}
        {view === 'form' && <Text size="xs" c="dimmed">{opened ? `Revision ${opened.revision}. Every save is checked against the whole setup.` : 'Checked against the whole setup when created.'}</Text>}
      </SaveLock>
      <ProblemAlert error={save.error ?? del.error} onReload={latest ? reload : undefined} />
      <Group justify="space-between">
        <Group gap="xs">
          <Button leftSection={<IconDeviceFloppy size={14} />} loading={save.isPending} disabled={!dirty || !!parsed.error || (isNew && (!id.trim() || !!idError))}
            onClick={() => save.mutate({ id: id.trim(), doc: parsed.doc }, { onSuccess: (r) => onSaved?.(r) })}>{isNew ? `Create ${noun}` : 'Save'}</Button>
          {!isNew && dirty && <Button variant="default" disabled={save.isPending} onClick={() => { setText(pretty(opened.doc)); save.reset() }}>Undo changes</Button>}
        </Group>
        {allowDelete && !isNew && (
          <Button variant="subtle" color="urgent" leftSection={<IconTrash size={14} />} onClick={() => setConfirmDelete(true)}>Delete</Button>
        )}
      </Group>
      <ConfirmModal opened={confirmDelete} onClose={() => setConfirmDelete(false)} title={`Delete ${noun} ${id}?`} confirmLabel="Delete" color="urgent"
        loading={del.isPending} onConfirm={() => del.mutate(opened!.revision, { onSuccess: () => onDeleted?.() })}>
        <Text size="sm">The setup is checked first: if anything still refers to it, nothing is deleted and you will see what.</Text>
      </ConfirmModal>
    </Stack>
  )
}
