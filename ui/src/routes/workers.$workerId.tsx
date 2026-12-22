import { Group, Stack, Text } from '@mantine/core'
import { createFileRoute } from '@tanstack/react-router'
import { AnchorLink } from '@/components/AnchorLink'
import { PageHeader } from '@/components/PageHeader'
import { useWorker, WorkerCard } from '@/components/terminal/WorkerCard'
import { fmtDateTime } from '@/lib/format'

export const Route = createFileRoute('/workers/$workerId')({ component: WorkerPage })

/** One worker: its terminal, live while it runs and a replay after, and what it was given. */
function WorkerPage() {
  const { workerId } = Route.useParams()
  const w = useWorker(workerId).data
  return (
    <>
      <PageHeader title={`Worker ${workerId}`} description={w ? `For ${w.operator}, in brain session ${w.thread}` : undefined} />
      <Stack>
        {w && (
          <Group gap="lg">
            <Text size="xs" c="dimmed">Started {fmtDateTime(w.started)}</Text>
            {w.ended && <Text size="xs" c="dimmed">Ended {fmtDateTime(w.ended)}</Text>}
            <Text size="xs" c="dimmed">Directory <span className="mono">{w.dir}</span></Text>
            <AnchorLink to="/workers" size="xs">All workers</AnchorLink>
          </Group>
        )}
        <WorkerCard key={workerId} id={workerId} maxHeight="75vh" link={false} />
      </Stack>
    </>
  )
}
