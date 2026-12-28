import { ActionIcon, Alert, Badge, Button, Card, Group, NumberInput, Select, SimpleGrid, Stack, Text, Textarea, TextInput, Tooltip } from '@mantine/core'
import { IconMicrophone, IconSparkles, IconTrash, IconVolume } from '@tabler/icons-react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { createFileRoute, Link } from '@tanstack/react-router'
import { useState } from 'react'
import { api, check, unwrap, type Schemas } from '@/api/client'
import { AudioClip } from '@/components/AudioClip'
import { ConfirmModal } from '@/components/ConfirmModal'
import { DataTable, type ColumnDef } from '@/components/DataTable'
import { ErrorAlert } from '@/components/ErrorAlert'
import { PageHeader } from '@/components/PageHeader'
import { SaveLock } from '@/components/SaveLock'
import { fmtAgo, fmtDateTime } from '@/lib/format'
import { notifyOk } from '@/lib/notify'
import { useUnsaved } from '@/lib/unsaved'

export const Route = createFileRoute('/voice')({ component: Voice })

type Line = Schemas['VoiceLine']
type Side = Schemas['VoiceSide']

const statusKey = ['voice', 'status']
interface LineFilter { q: string; category: string; voice: string }
const ALL: LineFilter = { q: '', category: '', voice: '' }
const linesKey = (f: LineFilter) => ['voice', 'lines', f.q, f.category, f.voice]
const madeWith = (l: Line) => [l.provider, l.model].filter(Boolean).join(' · ')

const COLOR: Record<string, string> = { ok: 'location', degraded: 'yellow', down: 'urgent', unavailable: 'urgent', off: 'gray' }

function SideCard({ title, side, providers }: { title: string; side: Side; providers: string[] }) {
  return (
    <Card p="sm">
      <Group justify="space-between" mb={4}>
        <Text fw={600} size="sm">{title}</Text>
        <Badge variant="light" color={COLOR[side.state] ?? 'gray'}>{side.state}</Badge>
      </Group>
      <Text size="xs" c="dimmed">{side.provider ? `provider ${side.provider} · ` : ''}since {fmtAgo(side.since)}</Text>
      {side.error && <Text size="xs" c={side.state === 'off' ? 'dimmed' : 'urgent.4'} mt={4}>{side.error}</Text>}
      <Text size="xs" c="dimmed" mt={4}>In this build: {providers.length ? providers.join(', ') : 'no providers yet'}</Text>
    </Card>
  )
}

/** Text to speech and speech to text (docs/voice.md): their health, the system lines, and every stored voice line. */
function Voice() {
  const qc = useQueryClient()
  const st = useQuery({ queryKey: statusKey, queryFn: async ({ signal }) => unwrap(await api.GET('/voice/status', { signal })), refetchInterval: 15_000 })
  const [filter, setFilter] = useState<LineFilter>(ALL)
  const [model, setModel] = useState('')
  const lines = useQuery({
    queryKey: linesKey(filter),
    queryFn: async ({ signal }) => unwrap(await api.GET('/voice/lines', {
      params: { query: { q: filter.q || undefined, category: filter.category || undefined, voice: filter.voice || undefined } }, signal,
    })).items,
  })
  // Every line, for the filters' choices and the stock-line counts.
  const all = useQuery({ queryKey: linesKey(ALL), queryFn: async ({ signal }) => unwrap(await api.GET('/voice/lines', { signal })).items })
  const cats = useQuery({ queryKey: ['voice', 'categories'], queryFn: async ({ signal }) => unwrap(await api.GET('/voice/categories', { signal })).categories })
  const distinct = (xs: string[]) => [...new Set(xs.filter(Boolean))].sort()
  const categoryOptions = [
    { value: '', label: 'All categories' }, { value: '-', label: 'No category' },
    ...distinct([...(cats.data ?? []).map((c) => c.name), 'system', ...(all.data ?? []).map((l) => l.category ?? '')]).map((c) => ({ value: c, label: c })),
  ]
  const voiceOptions = [{ value: '', label: 'All voices' }, ...distinct((all.data ?? []).map((l) => l.voice)).map((v) => ({ value: v, label: v }))]
  const modelOptions = [{ value: '', label: 'Any model' }, ...distinct((all.data ?? []).map(madeWith)).map((m) => ({ value: m, label: m }))]
  const shown = (lines.data ?? []).filter((l) => !model || madeWith(l) === model)
  const filtered = filter.q !== '' || filter.category !== '' || filter.voice !== '' || model !== ''
  const set = (patch: Partial<LineFilter>) => setFilter((f) => ({ ...f, ...patch }))
  const [text, setText] = useState('')
  const [said, setSaid] = useState<{ audio: string; cached: boolean; text: string } | null>(null)
  // A line that was spoken is in the list.
  useUnsaved(!!text.trim() && text !== said?.text)
  const speak = useMutation({
    mutationFn: async (line: string) => unwrap(await api.POST('/voice/speak', { body: { text: line } })),
    onSuccess: (r, line) => {
      setSaid({ audio: r.audio, cached: r.cached, text: line })
      void qc.invalidateQueries({ queryKey: ['voice'] })
    },
  })
  const record = useMutation({
    mutationFn: async () => unwrap(await api.POST('/voice/system-lines')),
    onSuccess: (r) => {
      notifyOk(r.recorded ? `Recorded ${r.recorded} system line${r.recorded === 1 ? '' : 's'}` : 'The system lines are already recorded')
      void qc.invalidateQueries({ queryKey: ['voice'] })
    },
  })
  const [deleting, setDeleting] = useState<Line | null>(null)
  const del = useMutation({
    mutationFn: async (id: string) => check(await api.DELETE('/voice/lines/{id}', { params: { path: { id } } })),
    onSuccess: (_, id) => {
      closeFor(id)
      void qc.invalidateQueries({ queryKey: ['voice'] })
    },
    onError: (_, id) => closeFor(id), // the page shows why
  })
  // The dialog may be for another take by the time the answer comes.
  const closeFor = (id: string) => setDeleting((d) => (d?.id === id ? null : d))
  const columns: ColumnDef<Line>[] = [
    {
      header: 'Line', accessorKey: 'text',
      cell: (c) => (
        <Stack gap={2}>
          <Text size="sm">{c.row.original.text}</Text>
          <AudioClip id={c.row.original.audio_id} label={c.row.original.text} />
        </Stack>
      ),
    },
    {
      id: 'category', header: 'Category', size: 110, accessorFn: (l) => l.name || l.category || '',
      cell: (c) => c.getValue<string>() ? <Badge variant="light" color={c.row.original.name ? 'mcp' : 'gray'}>{c.getValue<string>()}</Badge> : <Text size="xs" c="dimmed">—</Text>,
    },
    { header: 'Voice', accessorKey: 'voice', size: 120, cell: (c) => <Text size="xs" className="mono">{c.getValue<string>()}</Text> },
    { id: 'made', header: 'Made with', size: 140, accessorFn: madeWith, cell: (c) => <Text size="xs">{c.getValue<string>() || '—'}</Text> },
    { header: 'Length', accessorKey: 'duration_ms', size: 70, cell: (c) => <Text size="xs">{(c.getValue<number>() / 1000).toFixed(1)} s</Text> },
    {
      header: 'Plays', accessorKey: 'plays', size: 80,
      cell: (c) => <Tooltip label={c.row.original.last_played_at ? `last ${fmtDateTime(c.row.original.last_played_at)}` : 'never replayed'}><Text size="xs">{c.getValue<number>()}</Text></Tooltip>,
    },
    { header: 'Made', accessorKey: 'created_at', size: 100, cell: (c) => <Tooltip label={fmtDateTime(c.getValue<string>())}><Text size="xs" c="dimmed">{fmtAgo(c.getValue<string>())}</Text></Tooltip> },
    {
      id: 'actions', header: '', size: 50, enableSorting: false,
      cell: (c) => (
        <Tooltip label="Delete this take: the line is made again the next time it is said">
          <ActionIcon variant="subtle" color="urgent" aria-label={`Delete ${c.row.original.text}`} onClick={() => setDeleting(c.row.original)}><IconTrash size={14} /></ActionIcon>
        </Tooltip>
      ),
    },
  ]
  const s = st.data
  return (
    <>
      <PageHeader title="Voice" description={<>Text to speech and speech to text. Every line she says is stored and replayed when she says it again. Providers, voice and models are in the <Link to="/settings">voice settings</Link>.</>} />
      <ErrorAlert error={st.error ?? lines.error} />
      {s && (
        <Stack mb="md">
          <SimpleGrid cols={{ base: 1, sm: 2 }}>
            <SideCard title="Text to speech" side={s.tts} providers={s.providers.tts} />
            <SideCard title="Speech to text" side={s.stt} providers={s.providers.stt} />
          </SimpleGrid>
          <Card p="sm">
            <Group justify="space-between" mb="xs">
              <Text fw={600} size="sm">System lines</Text>
              <Button size="xs" variant="default" leftSection={<IconMicrophone size={14} />} loading={record.isPending} onClick={() => record.mutate()}>Record missing</Button>
            </Group>
            <Text size="xs" c="dimmed" mb="xs">What she says on a call when one side is down, before hanging up. Until recorded, a short tone plays instead.</Text>
            <ErrorAlert error={record.error} />
            <Stack gap="xs">
              {s.system_lines.map((l) => (
                <Group key={l.name} align="flex-start" wrap="nowrap">
                  <Badge variant="light" color="mcp" w={90}>{l.name}</Badge>
                  <Stack gap={2} style={{ flex: 1 }}>
                    <Text size="sm">{l.text}</Text>
                    {l.audio ? <AudioClip id={l.audio} label={l.text} /> : <Text size="xs" c="dimmed">not recorded: a tone plays</Text>}
                  </Stack>
                </Group>
              ))}
            </Stack>
          </Card>
          <StockLines all={all.data ?? []} categories={cats.data ?? []} onPick={(c) => set({ category: c })} />
          <Card p="sm">
            <Text fw={600} size="sm" mb="xs">Try a line</Text>
            <SaveLock save={speak}>
              <Group align="flex-end">
                <Textarea style={{ flex: 1 }} autosize minRows={1} maxRows={4} value={text} onChange={(e) => setText(e.currentTarget.value)}
                  placeholder="[laughs] The build is green." aria-label="Line to speak" />
                <Button leftSection={<IconVolume size={14} />} disabled={!text.trim()} loading={speak.isPending} onClick={() => speak.mutate(text)}>Speak</Button>
              </Group>
            </SaveLock>
            <ErrorAlert error={speak.error} />
            {said && <Group gap="xs" mt="xs"><AudioClip id={said.audio} label={said.text} /><Badge variant="light">{said.cached ? 'stored line' : 'new'}</Badge></Group>}
          </Card>
        </Stack>
      )}
      {s && s.tts.state === 'off' && <Alert color="gray" mb="md">Text to speech is off: set a provider in the voice settings.</Alert>}
      <Group mb="xs" align="flex-end">
        <TextInput placeholder="Search lines" value={filter.q} onChange={(e) => set({ q: e.currentTarget.value })} aria-label="Search lines" w={240} />
        <Select data={categoryOptions} value={filter.category} onChange={(v) => set({ category: v ?? '' })} aria-label="Category" w={170} allowDeselect={false} />
        <Select data={voiceOptions} value={filter.voice} onChange={(v) => set({ voice: v ?? '' })} aria-label="Voice" w={200} allowDeselect={false} />
        <Select data={modelOptions} value={model} onChange={(v) => setModel(v ?? '')} aria-label="Made with" w={220} allowDeselect={false} />
        {filtered && <Button variant="subtle" size="xs" onClick={() => { setFilter(ALL); setModel('') }}>Clear</Button>}
        {lines.data && <Text size="xs" c="dimmed">{shown.length} line{shown.length === 1 ? '' : 's'}</Text>}
      </Group>
      <ErrorAlert error={del.error} />
      <DataTable view="voice-lines" data={shown} columns={columns} getRowId={(l) => l.id}
        empty="No voice lines yet: they are stored the first time she says them." />
      <ConfirmModal opened={!!deleting} title="Delete this take?" confirmLabel="Delete" color="urgent" loading={del.isPending}
        onClose={() => setDeleting(null)} onConfirm={() => deleting && del.mutate(deleting.id)}>
        <Text size="sm">“{deleting?.text}” will be made again the next time she says it.</Text>
      </ConfirmModal>
    </>
  )
}

type Generated = Schemas['VoiceGenerateResult']

/**
 * Stock lines: said word for word where a moment needs a voice at once (a call's greeting). A model writes new ones for
 * a category in the persona's voice; each is spoken and stored.
 */
function StockLines({ all, categories, onPick }: { all: Line[]; categories: Schemas['VoiceCategory'][]; onPick: (category: string) => void }) {
  const qc = useQueryClient()
  const [category, setCategory] = useState<string | null>('greeting')
  const [count, setCount] = useState<number>(5)
  const [result, setResult] = useState<Generated | null>(null)
  const gen = useMutation({
    mutationFn: async (body: { category: string; count: number }) => unwrap(await api.POST('/voice/lines/generate', { body })),
    onSuccess: (r, { category }) => {
      setResult(r)
      const made = r.lines.filter((l) => l.line).length
      notifyOk(`Made ${made} ${category} line${made === 1 ? '' : 's'}`)
      void qc.invalidateQueries({ queryKey: ['voice'] })
    },
  })
  const have = (c: string) => all.filter((l) => l.category === c).length
  const about = categories.find((c) => c.name === category)?.about
  return (
    <Card p="sm">
      <Text fw={600} size="sm" mb={4}>Stock lines</Text>
      <Text size="xs" c="dimmed" mb="xs">
        Said word for word where a moment needs a voice at once: a call plays a greeting as it connects. A model (Opus) writes new
        ones for a category in the persona's voice, with audio tags; each is spoken and stored, three at a time.
      </Text>
      <Group gap={6} mb="xs">
        {categories.map((c) => (
          <Tooltip key={c.name} label={`Show the ${c.name} lines below`}>
            <Badge component="button" type="button" style={{ cursor: 'pointer' }} variant={c.name === category ? 'filled' : 'light'} color="mcp"
              onClick={() => { setCategory(c.name); onPick(c.name) }}>{c.name} · {have(c.name)}</Badge>
          </Tooltip>
        ))}
      </Group>
      <Group align="flex-end">
        <Select label="Category" data={categories.map((c) => c.name)} value={category} onChange={setCategory} w={160} allowDeselect={false} />
        <NumberInput label="How many" min={1} max={50} value={count} onChange={(v) => setCount(typeof v === 'number' ? v : 5)} w={110} />
        <Button leftSection={<IconSparkles size={14} />} disabled={!category} loading={gen.isPending} onClick={() => gen.mutate({ category: category ?? '', count })}>Write and record</Button>
      </Group>
      {about && <Text size="xs" c="dimmed" mt={4}>{about}</Text>}
      <ErrorAlert error={gen.error} />
      {result && (
        <Stack gap={4} mt="xs">
          {result.lines.map((l, i) => (
            <Group key={i} gap="xs" wrap="nowrap">
              {l.audio ? <AudioClip id={l.audio} label={l.text} /> : <Badge variant="light" color={l.error ? 'urgent' : 'gray'}>{l.error ? 'failed' : 'skipped'}</Badge>}
              <Text size="sm" style={{ flex: 1 }}>{l.text}</Text>
              {(l.skipped || l.error) && <Text size="xs" c="dimmed">{l.skipped || l.error}</Text>}
            </Group>
          ))}
          <Text size="xs" c="dimmed">Writing cost ${result.writer_cost_usd.toFixed(3)}; the speech is billed by the provider.</Text>
        </Stack>
      )}
    </Card>
  )
}
