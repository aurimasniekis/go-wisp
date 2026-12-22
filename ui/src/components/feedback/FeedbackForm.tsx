import { Button, Group, SegmentedControl, Stack, TagsInput, Textarea } from '@mantine/core'
import { IconThumbDown, IconThumbUp } from '@tabler/icons-react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useId, useState } from 'react'
import { api, unwrap, type Schemas } from '@/api/client'
import { ProblemAlert } from '@/components/ProblemAlert'
import { SaveLock, useDropWaiting } from '@/components/SaveLock'
import { DEFAULT_LABELS } from '@/lib/feedback'
import { notifyOk } from '@/lib/notify'

/** Leave feedback on a conversation or one of its items: a rating, labels and a comment (any one is enough). */
export function FeedbackForm(props: Props) {
  // One form per target: a draft does not carry over, and a send that waits for the network keeps its own.
  return <Form key={`${props.conversation}:${props.item ?? ''}`} {...props} />
}

interface Props {
  conversation: string
  item?: string
  labels?: string[]
  onDone?: () => void
  autoFocus?: boolean
}

function Form({ conversation, item, labels = DEFAULT_LABELS, onDone, autoFocus }: Props) {
  const qc = useQueryClient()
  const [rating, setRating] = useState<'' | 'good' | 'bad'>('')
  const [tags, setTags] = useState<string[]>([])
  const [body, setBody] = useState('')
  const addKey = [useId()]
  const dropWaiting = useDropWaiting(addKey)
  const add = useMutation({
    mutationKey: addKey,
    mutationFn: async (feedback: Schemas['FeedbackNew']) => unwrap(await api.POST('/feedback', { body: feedback })),
    onSuccess: () => {
      notifyOk('Feedback added')
      setRating('')
      setTags([])
      setBody('')
      void qc.invalidateQueries({ queryKey: ['feedback'] })
      void qc.invalidateQueries({ queryKey: ['conversation', conversation] })
      void qc.invalidateQueries({ queryKey: ['conversations'] })
    },
  })
  const empty = !rating && tags.length === 0 && !body.trim()
  return (
    <form onSubmit={(e) => {
      e.preventDefault()
      if (!empty) add.mutate({ conversation, item, rating: rating || undefined, labels: tags, body: body.trim() || undefined }, { onSuccess: () => onDone?.() })
    }}>
      <Stack gap="xs">
        <SaveLock save={add} mutationKey={addKey}>
          <SegmentedControl value={rating || 'none'} onChange={(v) => setRating(v === 'none' ? '' : (v as 'good' | 'bad'))} aria-label="Rating"
            data={[
              { value: 'none', label: 'No rating' },
              { value: 'good', label: <Group gap={4} wrap="nowrap" justify="center"><IconThumbUp size={14} />Good</Group> },
              { value: 'bad', label: <Group gap={4} wrap="nowrap" justify="center"><IconThumbDown size={14} />Bad</Group> },
            ]} />
          <TagsInput label="Labels" data={labels} value={tags} onChange={setTags} clearable placeholder="Pick or type labels" maxTags={20} splitChars={[',']} />
          <Textarea label="Comment" autosize minRows={2} maxRows={8} value={body} onChange={(e) => setBody(e.currentTarget.value)} autoFocus={autoFocus} />
        </SaveLock>
        <ProblemAlert error={add.error} />
        <Group justify="flex-end" gap="xs">
          {onDone && <Button variant="default" onClick={() => { dropWaiting(); onDone() }}>Cancel</Button>}
          <Button type="submit" disabled={empty} loading={add.isPending}>Add feedback</Button>
        </Group>
      </Stack>
    </form>
  )
}
