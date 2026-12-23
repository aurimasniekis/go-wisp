import { Alert } from '@mantine/core'
import { useQuery } from '@tanstack/react-query'
import { api, unwrap } from '@/api/client'

/** Says what an operator added under `id` would get back: nothing kept under an id goes away with its operator. */
export function OldOperatorData({ id }: { id: string }) {
  const q = useQuery({
    queryKey: ['operator-old-data', id],
    enabled: id !== '',
    queryFn: async ({ signal }) => unwrap(await api.GET('/config/operator/{id}/old-data', { params: { path: { id } }, signal })).items ?? [],
  })
  if (!q.data?.length) return null
  return (
    <Alert color="urgent" title="This id already has data">
      An operator added as {id} gets back what is kept under it: {q.data.join(', ')}. Accounts linked to the id see the
      operator at once. Unless this is the same person, choose another id.
    </Alert>
  )
}
