# Brain

The brain does the assistant's work. The [Front](front.md) talks; the brain acts. It has no persona, never
speaks to the operator directly, and reaches them only through notes the Front turns into replies, messages,
voice or calls.

The brain runs as **sessions**: several at a time per operator, each one job with its own thread. A session is
woken by more than the Front: schedules, Pulse events and state changes, API calls and its own workers. Whatever
belongs to a session, by thread, subscription or worker, goes back to that session.

This document describes it: wakes, the router, sessions, their tools and questions, how the brain joins the
Front, the items they emit, the sessions kept across restarts, the Pulse feed (over NATS), and the workers sessions
hand code and commands to.

## Why this shape

A spike measured the design with a simulated household (reminders, calendar, contacts, music, home, Pulse) and
deterministic checks, 23 scenarios on a virtual clock plus real interactive Claude Code workers. It found:
- Sonnet passed 96/96 runs, at $0.09 a scenario. A turn takes 5.8 s p50 and 7.4 s p90.
- Haiku is 13× cheaper but passed 89%. It left sessions open, and it talked when it should have stayed quiet.
- The deterministic router sent 100% of wakes to the right session.
- Each failure was fixed by a rule in code, not by a hint in the prompt:
  - `finish` is refused until the operator has been told something;
  - a turn that leaves nothing to wait for ends the session;
  - an API wake reopens a finished thread.

So routing, waiting and bookkeeping are code. The model does the work and writes the notes.

## Wakes

Every input to the brain is a **wake**:

| Field | |
|---|---|
| `origin` | `front` (a task or an answer), `schedule` (a timer), `event`/`state` (Pulse), `api`, `worker`, `routine` |
| `thread` | the session it belongs to, when known |
| `subject` | an event's subject, such as `evt.backup.nightly.failed` |
| `text`, `data` | what happened |
| `note` | why the session asked for this wake (a subscription's or timer's note) |

## The router

The router is code, with no model. It tries these in order:
1. **Thread:** a wake with a thread goes to that session: Front continuations and answers, API calls about
   a job, the session's own timers and workers.
2. **Subscriptions and watches:** an event goes to every session subscribed to its subject (NATS wildcards
   `*` and `>`, plus an optional filter on its data). A state change goes to every session watching that
   state with a matching condition (`changed`, `= value`, `!= value`).
3. **Routines:** an event, a state change or a cron tick that matches a routine starts a **new** session. The
   routine's description becomes the session's purpose.
4. **New task:** a Front task with `new` starts a session for it.

Anything else is recorded as `brain.unrouted`. A Front or API wake on a finished thread reopens it, so the
operator can follow up on a job days later and an outside system can deliver what a session waited for.

## Sessions

A session is one headless Claude Code conversation (go-x `claude/headless`) with one purpose.
- **One turn at a time.** Wakes that arrive during a turn are queued, and a burst is merged into the next
  turn, so ten events cost one turn.
- **No process between wakes.** The process ends after each turn, and the next wake resumes the
  conversation (`--resume`). State lives in the conversation and the database, not in a running process. The one
  exception is a yes that waits for a newer message to be read ([Workers](#workers)).
- **Turns at once.** At most `--brain-parallel-turns` ([Sandbox](#sandbox)) sessions of an operator are in a turn.
  The others wait in line, with state `queued`:
  - **The operator's jobs go first.** A session the operator waits for, one with a message of theirs to take (origin
    `front`) or one that still owes them an answer (its rescue included), starts before those that only have routines,
    events, state changes, timers, worker reports or API wakes. Within each group they start in the order they joined
    the line. A session already in line moves up when a message of the operator joins it. No running turn is
    interrupted.
  - **The others are not starved.** The line counts the turns of the operator's jobs that start ahead of another
    session that was in line before them. After three, the first of the others is next. The count starts again when one
    of the others starts, and when none of them is left in line. It is one count for the line, not one for each
    session: the turn goes to whichever of the others is first then, which may have just joined (a session that was
    passed three times may have moved up to the operator's meanwhile), and a session behind other waiting ones can be
    passed more often.
  - Wakes that arrive meanwhile join the waiting turn. So does a message that calls the job off: the session reads it
    together with the job.
  - A session with more wakes after its turn goes to the end of the line. A session counts until its turn's process
    has ended, and through the advice a rescue starts with. The rescue's own turn goes to the end of the line.
  - The line holds up nothing else. The Front takes messages, timers and routines fire on time, and a start's
    [retries](#sessions) are counted when it is tried. A question the operator answered does not expire while the answer
    waits, and a worker's permission request does not run out ([Workers](#workers)).
  - What waits is saved and comes again after a restart. The line is then made anew: the sessions the operator waits
    for and one of the others, in the same order as above, oldest first within each group. The rest, such as routines
    whose turn was cut after it had begun, join later, one at a time ([Stored state](#stored-state)). A job that
    waited for its rescue still ends with a result or with word to the operator that there is none.
  - The [advisor](#advisor) runs beside the limit: the turn that asks it waits for it, and so may the Front.
  - **The operator is told** when a job they wait for has been in line for 10 seconds: which job it is, that it
    waits because other work is running, and that it starts by itself. It is said once for each wait, and never for a job nobody waits for. A wait
    begins when the job joins the line, or when the operator begins to wait for one already in it, and ends when its
    turn starts; a restart or a setup change makes the line anew, and a wait with it.
    - It is a [note to the Front](#notes-to-the-front) (`tell`, marked `waiting="yes"`), so it arrives where the job's
      news does: in the chat, spoken in a call that is on, and in the app alone for a job asked there. It never makes
      a call ring.
    - It is not the job's answer: the job still owes one, and it ends no progress in the app, answers no question
      and is not given again after a restart.
    - When the job starts, the notice is withdrawn if it is not out yet, also while the Front is putting it into
      words. A job leaves the line only by starting.
    - **A call-off can't be told apart** from any other message, so it doesn't withdraw the notice. When a message of
      the operator joined the waiting job, the notice adds that it is read then.
- **States:**
  - `active`: in a turn;
  - `queued`: its turn waits in line;
  - `idle`: waits for wakes;
  - `waiting`: a question is open;
  - `done`;
  - `failed`: only sessions stored by earlier versions; a message on the thread reopens one.
- **Holds:** a session holds subscriptions, watches, timers, workers and at most one open question. `finish`
  drops them all. A turn that ends with nothing held and no question open also ends the session, so a job
  can't be left open by mistake.
- **After `finish`:** what still waits when the turn ends and the session asked for itself (a timer, an event,
  a worker's report) is dropped, with or without a restart, and recorded as `brain.dropped`. A message of the
  Front or the API is kept and reopens the session, and so is a question that ran out in that turn, as the
  operator was promised its default.

**A start that fails** (Docker refuses, the container is restarting, the process dies at once) is a failed
turn: the session keeps what it holds. When the operator is waiting for an answer, it is rescued once, and then
they are told the job stopped (below). The next turn gets the wakes no model saw: every message of the
Front, unless the operator was told that the job stopped, and 20 of the others. So the operator's words are
never dropped without telling them. When there are more, those that came again since go first, then the oldest. One wake
names what was left out (up to 20 names, then a number), so the session reads it, or the note below lists it. The wakes
that are left out are recorded as `brain.dropped`, so that nothing gives them again after a restart.

**A turn that fails after a good start** (an API error, a timeout) is tried again the same way, when the operator was not
waiting for it and the turn told them nothing. The session gets its wakes again with a notice that its last turn on
them failed, and that it is to check what it already did. When the turn sent a note, or finished the job, it is not
repeated. When the operator was waiting, it is rescued ([Advisor](#advisor)).

**Retries.** Wakes that nobody is told about (a reminder, a worker's report, an expired question, an event, a
routine run) are tried again 1, 5 and 15 minutes after the failure before. When the third retry fails too, the
operator gets one note that says what was not done, and those wakes are dropped. A session that then has nothing
to wait for (no subscription, watch, timer, worker, question or queued wake) ends with outcome `failed`; so a
routine run ends, and the next one is on schedule. A session that still holds something keeps it, and a later
wake gets its own retries.

- A message on the thread (from the Front or the API) starts the session at once and stops its retries; if that
  start fails too, they begin again. A session that ends is not retried.
- Any other wake during a wait also starts the session, with the wakes kept so far. If that start fails, it
  does not count, and the next retry stays when it was. A wake that joins late shares the retries that are left.
- **Routines:** while a run waits for its retry, the next run on schedule takes its place, and the routine's next event
  or state change joins it. Its retries go on as they were. The operator hears of the failure once per routine, and not
  again until one of its runs works, also over a restart.
- Retries of different sessions start at least 5 s apart, so sessions that failed together don't start all at
  once.
- The count and the time of the next retry are saved with the session, so they go on after a restart. A saved
  time more than 15 minutes ahead (the clock was set back) is brought down to 15 minutes from the start.

**Reopened.** A finished or failed session that a message reopens loses its old summary and outcome. So does one whose
message comes just as it ends.

**A lost container.** When a start fails and the brain's container is gone (removed, or stopped and still stopped
2 s later, so a restarting one is kept), wisp starts a new one, once per lost container, and the start runs there.

**When the brain can't start.** The brain needs its container. While there is no Docker daemon wisp can use (none
answers, say when wisp is up before Docker after a reboot, or it refuses access), or the daemon answers and
`docker run` fails (the image can't be pulled, say), the operator's assistant starts without its brain: the Front
answers, takes no task and says that it can't do the work now. Routines, reminders, the brain's news and its Pulse
feed wait. The `assistants` health check is degraded (`not_started`) with Docker's own message, which the log has as a
warning too. wisp tries again after 3 s, then after twice as long each time, up to 1 minute: once the daemon answers, it
starts a new assistant beside the one without a brain, which goes on answering, and replaces that one only when the new
one has its brain. Assistants that have their brain are not restarted, and an operator's assistant is not replaced
while they are on a call.

**When the assistant can't start.** While something else it needs is missing (a credential, say), an operator's
assistant does not start at all: there is no chat, reminder or routine for that operator.
wisp tries again with the same delays, for as long as it runs; a setup change drops the pending try and starts the
assistants anew, and shutdown stops it. Other operators' assistants are not restarted. The `assistants` health check is
degraded (`not_started`) meanwhile and recovers by itself; the Health page has the reason. The log has the first
failure as a warning, then one warning in 10 minutes (the tries between are at debug level). Once it starts, its stored
sessions come back ([Stored state](#stored-state)), its Telegram account is looked up, and what a restart cut is
answered. A change to the setup waits while a call is going, also one that started while the change waited its turn.

A setup that doesn't load stops a start before it gets to the operators. When `wisp serve` starts, and when it
restarts the Telegram account, such a start is tried again with the same delays until it works; a change to the
Telegram settings or to a secret brings the next try forward. The `telegram` health check is degraded
(`not_started`) meanwhile. The same goes for the assistants' own first start (from the web chat, say), which the
`assistants` check reports and the next use tries too.

A change to a running setup that doesn't load ends nothing: the assistants go on with the setup before it, a start
or a resume under way included, and the load is tried again with the same delays. It is logged as a warning, then
once in 10 minutes, and the `assistants` check is degraded (`setup_unreadable`) until a setup loads.

Every docker command of the start is bounded: the daemon has 30 s to answer (`docker version`), `docker run` has
10 minutes, a first pull of the image included, and removing the container at shutdown has 30 s, the operators' containers all at once. A first pull that
takes over 10 minutes is cut and tried again, so pull a large image beforehand. When a `docker run` is cut (by the
limit, a setup change or shutdown), wisp removes its container, looking again 2 s later for one the daemon made
after all. A container still left behind is removed when wisp starts again; when Docker is down at that start,
before the first brain container. When that removal fails, a later container start tries again, at most once in 10
minutes and without waiting for it. It leaves the containers of the running wisp alone.

**A lost conversation** (no volume: `wisp chat`, the playground) is begun afresh: the turn says that the earlier
one is gone and to check what was done before repeating it, carries the memory block again, and a
`brain.problem` is recorded. An answer the operator gave to the old one allows no worker's request
([Workers](#workers)).

### Stored state

A live assistant's sessions are kept in the main database (`brain_sessions`, `internal/brainstate`): purpose,
state, holds, open question, Claude Code session id and counts, written after every change (each change emits
an item, which marks the session to save) and once more when wisp stops. Before a turn's `brain.turn` item, which says
that the brain has the turn's wakes, the session is saved with them: a kill between the two loses no job. A stop cuts that
save and the turn with it, unrecorded: the last save has the wakes, and the next start gives them once. Its container's `/work` is a Docker
volume per operator (`wisp-brain-<operator>`), so the conversations survive as well. After a restart:

- Sessions come back `idle`, `waiting` or `done` as they were; the next wake resumes the conversation.
- Timers and question expiries that fell due while wisp was down fire at once when the assistant starts; cron
  routines start from now (missed runs are skipped). With Telegram off, the assistants start at the first chat
  message, so a due reminder waits until someone writes in the web chat. Once a message was sent from the iOS app,
  they start with wisp.
- Sessions the operator waits for, with a message of theirs to be given again or an answer still owed
  ([Turns at once](#sessions)), join the line at once. The others with wakes to be given again join it one at a time,
  5 s apart, and a session that waits for a retry goes on waiting until its time.
- A session whose turn was cut by the shutdown, or whose workers stopped with it, is woken (origin
  `restart`) to check what was done or start new workers. A turn counts as cut when it ended with an error
  after wisp began stopping, when it was still running after the 5 s wisp waits for it, or when the session
  was saved active (wisp was killed). The first two don't count for a turn that had called `finish` and owes the
  operator no answer (a message that only waits behind it doesn't count as owed): the job is over and isn't done
  again. A note of it that the Front had not told yet is handed to the Front (below). One that still owes an
  answer is cut, and its `finish` doesn't count. A turn that ended well, or failed by itself, is over even while
  its process is still closing, and isn't given again. A failed one's rescue is saved first, also when the turn
  had called `finish` (the session is then open again), and stays the session's only one across the restart. The cut turn's wakes and the ones still queued are saved and come again
  with the notice, under new ids (`data.again` names the first), so the task isn't lost and its reply still
  threads. After a kill in mid-turn, once its process had
  started, only the notice comes: the turn's words are left to Claude's own transcript.
- A task or wake that arrives while wisp is closing is saved with what waits and given after the restart. One
  that arrives once the sessions are saved for the last time is refused (`brain.ErrClosing`): the API answers it
  as unavailable, to be sent again. A task of the Front's does not come that late, as below.
- **The Front too:** an operator message or a brain note of the last 15 minutes that no Front block answers
  (wisp stopped during its turn) is handed to the Front again, so the operator isn't left waiting. A message
  waits for its channel's gateway, a note for every one that is still connecting (not for Telegram when it is off
  or the operator has no account), up to 2 minutes for all of them together. A stop or a setup change ends that
  wait at once, and what is left goes to the next start or the new assistant. Not a call's words (the call ended with the restart), not the
  playground's, not one the Front was given three times already (a record of a turn that never began is no try; the
  drop is logged, and for a message the operator is told once, on its source), and not a note the brain withdrew before it
  reached the Front (it asked for advice: `brain.advice`'s `withdrawn`) (`internal/live/resume.go`). A Telegram
  message the stop cut before it reached the Front is read again by the gateway
  ([gateways.md](gateways.md#over-a-restart)). A question, or the note that says it is still open, isn't given again once the question expired or was closed
  (`brain.ask_end`): the job's next note says what came of it. A note of a job that was asked in the iOS app counts for
  24 hours, and is passed on as it is after the third try ([ios-app.md](ios-app.md#after-a-restart)).
- **A setup change** rebuilds the assistants. It waits for the operator's own turns, but ends a turn about the
  brain's notes: the new assistant's Front gets the unanswered notes as above. What an ended assistant's Front
  had already said is still delivered.
- **A question given again** to the Front (after a restart or a setup change) counts as shown to the operator
  from when it is then passed on ([workers](#workers)); one that reached only the iOS app's log late, from when it did
  (`Supervisor.ShownLate`). The [times of each place](#workers) are stored with it. A plain question stored without that time can also be
  answered by words written after it was asked, as one stored by an earlier version must be. Such a question, when
  closed that way before it was passed on, counts as one the operator had not seen: their first answer after it is
  told doesn't allow a permission request.
- **A Front turn under way when wisp is told to stop** is ended at once, whether or not its model would answer.
  It leaves no block and hands no task over, and what it had, or what waited behind it, is given again as above.
  A turn that had its answer by then is finished: the brain is still open for its tasks and the gateways for its
  reply, so neither comes again. A turn about the brain's notes is one of these, and a
  note whose turn would begin after the stop is left for the restart. A stop waits up to 20 s in all for such turns
  (`internal/live`, `Drain`), counted from when it was told to, also while a setup change is under way, and then
  cuts a send of the brain's news that is still under way. A reply
  that cannot be delivered even so counts as answered and is not sent again, like any failed delivery.
- **The words of a call** are not given again: the call ends with the restart, so there is nothing to answer them
  on. They stay in the conversation's items, but no task is made of them; say it again, in a chat or the next
  call.
- Done and failed sessions are kept for a week, so a follow-up on their thread still reaches them.

The playground's brain and `wisp chat` stay in memory.

### Sandbox

Sessions run in a container (go-x `hostexec`) with every tool and **no permission prompts**
(`bypassPermissions`). The container is the sandbox; the brain never asks the operator to approve its own
actions. Each session gets its own working directory in the container (`/work/<thread>`). Its skills are
written to `.claude/skills` there.

Every launch is configured through go-x `claude/settings`: a profile is rendered and written into the
container before claude starts. Its parts:

- **Config directory:** one for the brain (`/work/.claude-config`), not the image user's `~/.claude`. Its
  `launch/` files hold the session settings, the MCP configuration and the brain prompt.
- **Project scope:** the session's working directory, with the skills.
- **Credential:** goes into the process environment only.

The `brain` MCP server is served from the wisp process and bridged into the session (go-x `mcpbridge`). Its
tools act on the session itself, so nothing about it enters the container.

**Limits.** Every brain container starts with no Linux capabilities (`--cap-drop ALL`), `no-new-privileges` and
bounded memory, CPU and processes. `wisp serve` and `wisp chat` take these flags, each with an environment variable
as its default. An empty value means the default; an invalid one stops the command at start.

| Flag | Variable | Default | Value |
|---|---|---|---|
| `--brain-parallel-turns` | `WISP_BRAIN_PARALLEL_TURNS` | `4` | Turns at once in a container; more wait ([Sessions](#sessions)). `0` is no limit. wisp keeps to it, not Docker. |
| `--brain-memory` | `WISP_BRAIN_MEMORY` | `2g` | At least `6m`: bytes, or a number with `b`, `k`, `m` or `g`. No swap is added. |
| `--brain-cpus` | `WISP_BRAIN_CPUS` | `2` (1 on a one-CPU machine) | CPUs, such as `1.5`. The default counts wisp's own CPUs, not a remote Docker daemon's. |
| `--brain-pids` | `WISP_BRAIN_PIDS` | `512` | Processes and threads at once. |
| `--brain-network` | `WISP_BRAIN_NETWORK` | Docker's default network | An existing Docker network. |

The limits are per container, shared by the turns running in it. Raise `--brain-parallel-turns` only with
`--brain-memory`. A turn takes about 140 MB before the commands it runs, and it may have an advisor of the same size
beside it. Four turns, each with its advisor, are 8 × 140 MB = 1.1 GB: about 0.4 GB of a 1.5 GB container, or 0.9 GB
of the default 2 GB, is left for commands. A claude that ends with exit status 137 was
killed, and the memory limit is a likely cause.

**Network.** The default network usually reaches the local network and may reach services on the host. To keep
brains off them, create a network, restrict it with the host's firewall and name it with `--brain-network`; wisp
does not filter traffic itself. A named network alone does not keep brains off the local network or the host: only
the firewall rules do. The network must still reach the model's API and the brain's MCP servers.
`host` and `container:…` are refused. A network that does not exist is reported when a brain starts.

**Enforcement.** The Docker daemon enforces memory, CPU and process limits through cgroups. A daemon without them
(rootless without cgroup v2 delegation, say) still accepts the options, and `docker inspect` shows them, but
nothing is limited. Check with `docker info --format '{{.CgroupDriver}} {{.MemoryLimit}} {{.PidsLimit}}'`: a driver
of `none` or a `false` means the limits are not applied. `wisp serve` warns once at start when the daemon reports
that it can't enforce the memory or process limit. Capabilities and `no-new-privileges` don't need cgroups.

### MCP servers

The operator's services (reminders, calendar, music, Pulse, …) are MCP servers named in the setup's `mcp`
section. The `brain` section lists the ones sessions get. Each launch gets them through its profile:

- **Servers:** a `--mcp-config` file with `--strict-mcp-config`. A session gets the listed servers and the
  `brain` server, and nothing from a `.mcp.json` it could write itself.
- **Secrets:** referenced by name, as `${ORBIT_TOKEN}` in a header, URL, command, argument or env value, and
  never written into the setup. The values come from the secrets store, then wisp's environment, when the
  brain starts. A server with a missing one (and no default, `${NAME:-value}`), or one the setup doesn't
  define, is left out: the brain starts with the others, a `brain.problem` item and a warning say which and
  why, and the `assistants` health check is degraded until it's fixed. Adding the secret restarts the live
  assistants with it. The values go into claude's process
  environment only, never into a file or onto a command line. Claude Code expands the references itself.
  Use names of your own (`ORBIT_TOKEN`). In a remote server's URL and headers, Claude Code reads its own
  credential variables, and other well-known ones such as `NPM_TOKEN`, as empty.
- **Deny lists:** a server's `deny` list becomes deny rules (`mcp__<server>__<tool>`) in the session
  settings. Claude Code enforces deny rules in `bypassPermissions` mode too.
- **Every session gets every server** for the brain: what a job needs is the brain's call, not the Front's.

A session runs with every tool and has a shell, so **it can read these secrets from its environment**.
Give the brain tokens meant for it, with only the grants it needs, such as a Pulse token that cannot
publish. The same `mcp` section will configure workers and other Claude Code launches the service makes;
each names the servers it gets.

A server that fails to connect does not stop the turn. Its name and status go into a `brain.problem` item.

### Envelope

Each turn is one user message:

```text
<turn now="Mon 2026-12-14 08:05" zone="Europe/Vilnius">
<session origin="front" started="Mon 2026-12-14 08:00">text Tom that I'm running late</session>
<wakes>
<wake origin="front" at="Mon 2026-12-14 08:05">Tom Hill</wake>
</wakes>
<mine>
<asking>Which Tom: Tom Baker or Tom Hill?</asking>
</mine>
</turn>
```

## Session tools

The `brain` MCP server is bound to the session that calls it.

| Tool | |
|---|---|
| `note(kind, text, urgency, via, content, files)` | Tells the operator something through the Front. `kind` is `tell`, `call` (time-critical) or `hold` (for when they are free). `via` is a hint: `text`, `voice` or `call`. `content` is what the operator asked to get (a menu, a list, a draft), whole and in its original language, which the Front passes on as it is. `files` (up to 10 of the operator's file ids, not on `hold`) go with it ([Files](gateways.md#files)). |
| `ask(question, urgency, default, wait_minutes, permissions, always)` | Asks one question (see [Questions](#questions)); refused after `finish`, as nothing would wait for the answer. `permissions` names the workers' requests it is about, and `always` says that the question asks for the rest of the job (see [Workers](#workers)). |
| `subscribe(subject, filter, note, repeat)` | Wakes the session on matching Pulse events, once by default. |
| `watch_state(name, condition, note, repeat)` | Wakes the session when a state matches. |
| `wake_at(at \| in_minutes \| cron, note)` | Wakes the session later. A timer wakes the session, not the operator; reminders for the operator are the reminders tool's job. |
| `cancel(id)`, `list_mine()` | Manages what the session holds. |
| `finish(summary, outcome)` | Ends the job. It is refused while a question is open, and in a job the operator started, until the operator has been told something. `outcome` is `done` (the default) or `failed`, which is refused until the session asked for advice with `stuck`. The summary goes to the items, not to the operator. |
| `memory_search(words)`, `memory_read(path)`, `remember(text)` | The operator's memory, when it is on ([Memory](memory.md)): search and read its notes, and keep a lasting fact as evidence for the next dream (never a note at once). A `<memory>` block comes before a turn when the memory changed since the session last saw it. |
| `stuck(problem, tried)` | Advice when the session is about to tell the operator it couldn't do the job (see [Advisor](#advisor)). |
| `start_worker(goal, attachments)`, `worker_status`, `worker_read(history)`, `worker_send(text, attachments)`, `decide_permission(permission, allow, always)`, `worker_stop` | The session's workers (see [Workers](#workers)), when serve runs them. A session sees and drives only its own. `attachments` copies the operator's files into the worker's `attachments/`, at the start or later. |
| `attachment(id)` | A file the operator sent ([gateways.md](gateways.md#files)): an image (up to 5 MiB) as an image, a text file (up to 200 KiB) as text, anything else described, for a worker. Only the session's operator's files. |
| `share_file(worker, path)` | Keeps a file from one of the session's workers' folders (up to 20 MiB; links are followed, nothing outside the folder) as one of the operator's files, to send with `note`. |

## Advisor

A session that fails tends to stop and say "couldn't", even when another way was at hand: it did the wrong job
(it cleaned up a repository itself when it was asked to tell a team to), or missed a tool. Before it tells the
operator it couldn't, it calls `stuck(problem, tried)`:

- A fresh session of a stronger model (`claude-opus-5-5`, `Config.AdvisorModel`) runs one turn on the same engine.
  It is given the job, the session's record (its last 60 wakes, tool calls with what came back, notes, problems
  and worker events), the problem, and every tool the session has: the brain's own and the operator's services',
  by name, as the MCP check last listed them. It can't act: every built-in tool and every MCP server is denied to
  it.
- Its answer is the tool's result: what the operator most likely wants, and the next steps with the exact tools,
  or, if nothing can work, what to tell the operator honestly.
- The turn's notes not sent yet (a note waits for the turn's end) are withdrawn, so the operator doesn't hear
  "couldn't" before the session knows. They count as never said: a turn that then fails, or says nothing more, is
  rescued (below).
- A session may ask `MaxAdvice` (2) times. `finish` with outcome `failed` is refused until it asked once.
- `brain.advice` records the problem, the advice (or why there is none), the cost and the withdrawn notes.

**Rescue.** A job the operator asked for doesn't end in silence either. When its turn fails (an API error, a
timeout), or ends without telling the operator anything and with nothing left to wait for, the advisor reads
its record, and the session is woken (origin `rescue`) with the advice, once (`MaxRescue`). That turn also gets
the operator's words of the failed one again, marked `again` (as are their words of a cut turn that a restart
gives again, not those that only waited behind it), unless the job was already finished. A process that did
not start counts as a failed turn. A message that only waits behind the turn doesn't count: it gets its own
turn. When the cause is a usage limit, the sign-in, missing credit or an overloaded or unreachable service, neither
the advisor nor another turn could get further: there is no rescue, and the operator is told at once, as below. claude
has retried an overloaded service by then (10 times, about 3 minutes).

When the job told the operator something before, the rescue also says that words such as "thanks" need no answer: if it then ends without a note, that is its decision, and nobody is told anything. Otherwise, if it still says
nothing, the runtime notes the Front that the job stopped without a result, and why: in plain words, saying that it
was not done when it never had a turn, else that part of it may already be done (a first turn that a restart cut
counts as one: it may have acted), and without
the error's text, which stays in the `brain.problem` item with its `cause`
([A session that fails](front.md#the-turn-loop): at a usage limit the note says when it resets). The Front handles its own
turns the same way ([front.md](front.md#the-turn-loop)).

## Questions

The brain asks only for a fact it cannot find or reasonably infer, such as which of two people with the same
name. It never asks for permission or confirmation, but for a worker's [permission request](#workers). A question is a note of kind `ask`. A session has at most
one open question; asking ends the turn, and the answer comes back as a Front wake on the thread.

**How long a question waits depends on its urgency.** The setup holds the defaults:

| Urgency | Waits | For example |
|---|---|---|
| `high` | 10 minutes | a worker waiting on a permission, something about to leave |
| `normal` | 30 minutes | which Tom to text |
| `low` | 24 hours | which day to book a haircut |

`wait` overrides the default when the job has a deadline of its own ("before the shop closes at 20:00").

**A question may carry a default**, the answer the session goes with when nobody answers. The note to the
Front carries the question, its default and when it expires. The Front can then say, for example, "Which Tom?
If I don't hear back by 10:40, I'll text Tom Baker."

When a question expires:
- The question closes, and its expiry is recorded as an item.
- The session is woken.
  - **With a default:** "No answer by 10:40; go with your default: Tom Baker." The session does that and
    tells the operator what it did.
  - **Without a default:** the session drops the job or the step, says what was not done, and finishes.
  - The operator is owed that word: when this turn fails or says nothing, the session is
    [rescued](#advisor) like one with their message. A start that fails is retried instead ([Sessions](#sessions)).
- An answer that arrives later still reaches the session on its thread. The session can then undo or redo
  what the default did.

A question about something irreversible (a payment, deleting data) has no default: it waits, and then it is
not done.

## Notes to the Front

The brain hands the Front a `front.Note`:
- `thread`;
- `kind` (`tell`, `ask`, `call` or `hold`);
- `urgency`;
- `via`;
- `text`;
- for a question, its `default` and `expires`.

A session's notes wait in its outbox until its turn ends, so the Front sees what one turn says in one turn of
its own. A question, a `call` or a `high` note goes at once, with whatever the outbox held before it. The word that a
job [waits for a turn](#sessions) is a note of wisp's own, not of a turn.

The Front's envelope shows them as attributes:

```text
<note id="n2" from="brain" thread="t1" kind="ask" urgency="normal" default="Tom Baker" expires="10:40">Which Tom: Tom Baker or Tom Hill?</note>
```

The Front hands the brain a `front.Task`:
- a new job, with `new`, in plain words;
- or an answer or a change for a job, with its `thread`.

When the task answers the operator's message, it also carries `said`: the message word for word, and, for a reply,
what it replied to (`reply_to`, see [Workers](#workers)). The Front's text
is its own words and can lose a name (a service's name read as an ordinary word), so the wake shows both, the
operator's in `<said>`, and the prompt says names and details there win. With `said` comes when they wrote it (`at`), which
is the wake's time too, however long the Front or a queue held it:

| Way in | The time that counts |
|---|---|
| Telegram text or file | when it was sent, by Telegram's clock |
| Telegram voice note | when they began to speak: when it was sent, less its length |
| Call | when they began to say it |
| Web chat, API channel, playground, `wisp chat` | when wisp received it, before it waits for a turn |
| A message given again after a restart | when it was first written |

## Joining the Front

The hub (`internal/hub`) holds one operator's Front and brain:
- What the operator says goes to the Front. The tasks a Front turn hands over go to the brain; a task the brain
  refuses (an unknown thread) becomes a problem in that turn's output. A turn that fails after it answered some
  messages still hands over the tasks of those answers, with its error.
- The brain's notes queue in the hub. When the Front is free, the queued notes go to it together in one turn,
  and that turn's deliveries and tasks are handled like any other.
- Both write to one item list under the operator's trace, and both show times in the operator's zone
  (`operator.zone`, an IANA name; UTC when empty).

`wisp chat` runs the hub when the setup's brain section has an image and a secret or the environment holds a
credential (`CLAUDE_CODE_OAUTH_TOKEN` from `claude setup-token`, or `ANTHROPIC_API_KEY`). The credential reaches the
container's environment only; it is never on a command line, in a log or in an item. `/event`, `/state` and
`/wake` stand in for Pulse and outside systems, and `/sessions` lists the brain's sessions.

## Pulse

A live assistant follows its operator's Pulse over NATS when the operator has a `pulse` section
(`internal/pulsefeed`, with go-pulse's Go SDK):

```yaml
pulse:
  url: tls://pulse.example.com:4222   # Pulse's NATS address
  creds: ${PULSE_CREDS}               # the operator's Pulse client (.creds), a secret
  api: https://pulse.example.com      # pulsed, for the keys that sign state changes
  subject: evt.>                      # what to follow; state changes are under it
  publish: true                       # publish what happens on wisp under evt.wisp.>
```

Create a Pulse client for wisp with a `subscribe` grant on `evt.>` (or narrower), and, to publish, a `publish`
grant on `evt.wisp.>`. Store its `.creds` as the secret, or as a file in the secrets folder
([console.md](console.md#secrets)). Pulse's MCP server stays for looking things up (tick it **Brain**); NATS is for following.

- **Start:** the feed subscribes to the subject (new events only), then reads each state's latest change event
  (`evt.pulse.state.changed.<name>`, last per subject from the `EVENTS` stream) and sets the states without counting
  them as changes (the brain is not woken).
- **Live:** every event goes to the assistant; a state change also sets the state. State changes are verified with
  pulsed's signing keys (`GET /api/v1/state-keys`); an unsigned or forged one is dropped and logged. A revision older
  than the one applied is skipped, so the starting read and a live change can't undo each other.
- Both go to the assistant: the computed status, then the brain's routing (subscriptions, watches, routines).
- **Failures:** NATS reconnects by itself; a session that fails connects again after 1 s, doubling to a minute, and
  is logged when its error changes. The Brain page shows each feed: connected or not, its subject, what it read and
  the last error.
- **Seeing it:** the Brain page's "States, events and status", and under Configuration › Status, "What the rules
  see", list each operator's current states, the latest event of each subject and the status the rules give, with
  each name copying as the expression that reads it (`states["me.location"]`, `events["evt.…"].data`).

Events published while wisp was down are not replayed. The playground and `wisp chat` take events and states by
hand.

### Publishing

With `publish: true`, the live assistant publishes what happens on wisp to Pulse, as `evt.wisp.<entity>.<action>`
events of type `wisp.<entity>.<action>.v1` (`internal/pulsefeed/publish.go`). **Metadata only:** ids, kinds,
sources, times, counts and costs. Never what was said: no message, reply, note, question or summary text, no
worker goal, no tool input or output.

| Subject | When | Data, besides `operator`, `conversation`, `thread`, `source`, `item` |
|---|---|---|
| `conversation.started`, `.ended` | a conversation starts or ends | origin, live, follows, started_at; at the end last_at, items, turns, sessions, cost_usd, problems |
| `message.received` | the operator writes or speaks | chars, files, stt_conf |
| `message.sent` | the Front replies, sends or calls | kind, target, chars, files |
| `task.created` | the Front hands the brain a task | — |
| `turn.completed` | a Front turn ends | ttft_ms, first_words_ms, total_ms, cost_usd, compacted |
| `status.changed`, `source.changed` | the operator's status, a source going live | status; active |
| `session.started`, `.woken`, `.finished` | brain sessions | origin, routine, model, mcp; origin, subject, ref; auto, turns, cost_usd |
| `wake.unrouted` | a wake no session takes | origin, subject |
| `note.created`, `ask.ended` | the brain tells or asks the operator | kind, urgency, via, files; outcome |
| `tool.called` | a brain tool call | name, is_error |
| `worker.<event>` | a worker starts, ends a turn, is blocked, asks permission, … | worker, phase, turn, blocked_on, reason, exit_code, permission, allowed, why |
| `call.<state>` | a Telegram call rings, goes live, ends | call, direction, reason |
| `file.received` | the operator sends a file | attachment, kind, mime, size |
| `guard.applied`, `problem.reported` | a runtime rule acts; something fails | rule; area |

The events wait in a queue of 1,024 while Pulse is away; more are dropped and counted, as is an event Pulse
refuses (a missing grant). The feed skips `evt.wisp.>` events coming back, so the brain is never woken by its own.
The Brain page shows what was published and dropped, and the last refusal. The playground doesn't publish.

## Items

Everything the brain does becomes an item in the same list as the Front's (see [Items](front.md#items)).
- **Actor** is `brain`, with the model and the Claude Code session id.
- **Thread** is the session's thread. The UI groups by it.
- **Span:** each turn is a span. Every item the turn causes (thinking, tool calls, notes, holds) is in it.
- **`caused_by`** links a turn to the wakes it handled.

| Type | When |
|---|---|
| `brain.session` | A session starts: thread, purpose, origin, routine, model. |
| `brain.wake` | A wake arrives: origin, subject, text, data, note. |
| `brain.route` | The router placed a wake: the session and the rule (thread, subscription, watch, routine, new). |
| `brain.unrouted` | A wake no session or routine wanted, and why. |
| `brain.dropped` | Wakes that get no turn: their ids and why. Their session had ended; or its start failed, and the operator was told that the job stopped (their own messages) or more than 20 others waited (the oldest of those). A task it names isn't given again after a restart ([ios-app.md](ios-app.md#after-a-restart)). |
| `brain.turn` | A turn starts: the envelope. The span of everything below. |
| `brain.thinking` | The model's thinking. |
| `brain.tool_call` | A tool call, written when its result comes: name, input, output (its first 64 KB) or error, when it was asked for (`at`) and how long its result took (`duration_ms`). A call that has no result when its turn ends is written then, as `unfinished`. |
| `brain.turn_end` | The turn's result: duration, process start, steps, tokens, cost, and any error. |
| `brain.turn_failed` | A turn, or its start, failed and has been seen to: `retry` says that the session is tried again at once. |
| `brain.note` | A note handed to the Front, questions included. |
| `brain.ask_end` | A question closed: `answered`, `expired` (with the default applied, if any) or `dropped`. |
| `brain.hold` | A subscription, watch or timer was added, fired, cancelled or dropped. |
| `brain.end` | The session ended: summary, outcome (`failed` when it says so), whether it ended by itself, turns, cost. |
| `brain.paused` | The session rests, with nothing queued: `waits_for` lists what wakes it again, in this order: `worker`, `answer` (to its question), `timer`, `event` (its subscriptions and watches), `retry` (a start that failed). It is left out when only a message does. |
| `brain.restored` | A stored session came back after a restart: its state, what it waits for (`waits_for`, as in `brain.paused`), and whether its last turn was cut or its workers stopped. |
| `brain.problem` | Something failed: a turn error, a refused tool call, MCP servers that did not connect, words of the operator's that did not count as the answer. |
| `brain.remember` | The session called `remember`: the fact, evidence for the next dream ([Memory](memory.md)). |
| `brain.advice` | The session called `stuck`: the problem, the advice or why there is none, the cost, the notes withdrawn. |
| `brain.worker` | A worker started (with its goal), ended a turn, waits on a dialog, asks or was answered a permission, is taken over or handed back, reports, works again (`working`, which wakes nobody and isn't published on Pulse), or ended. `worker` is its id, which names its recording. While it waits for permissions, `pending` lists them (`id`, `summary`), oldest first. |

## Setup

The `brain` setup section holds:

```yaml
brain:
  model: sonnet
  image: wisp-brain:latest     # the container image; without one the brain does not run
  max_turns: 40                # tool-use steps per turn
  turn_timeout: 10m
  ask_wait: {high: 10m, normal: 30m, low: 24h}
  routines:                    # each starts a new session with its description
    - {id: morning, cron: "30 7 * * 1-5", description: "Tell the operator today's calendar and the weather."}
    - {id: parcel, subject: evt.parcel.*.delivered, description: "Tell the operator what came."}
    - {id: leaving, state: home.away, cond: "= true", description: "Check the windows are closed."}
  workers:                     # read at each worker's start: a change applies to the next one
    allow: ["Bash(go test:*)"]        # rules every worker gets; auto mode settles the rest, or asks the operator
    model: claude-opus-5-5            # the workers' model (the default); an alias or a full id

mcp:                           # the operator's MCP servers, by name
  orbit:
    type: http
    url: https://orbit.example.com/mcp
    headers: {Authorization: "Bearer ${ORBIT_TOKEN}"}   # the value comes from wisp's environment
    deny: [delete_forever, empty_trash]                 # tools no session may call
    summary: tasks, reminders, groceries and notes      # what it is, for the assistant
    for: [brain]                                        # who may use it: brain, workers
  pulse:
    type: http
    url: https://pulse.example.com/mcp
    headers: {Authorization: "Bearer ${PULSE_TOKEN}"}
    for: [brain]
```

A server is a Claude Code MCP server definition: `type` (stdio, http, sse or ws), with `command`, `args` and
`env` for stdio, or `url` and `headers` for the others, and an optional `timeout` in milliseconds. `deny`,
`summary` and `for` are wisp's own keys. Unknown keys are refused.

**Who may use a server** is set on the server: `for` lists `brain` (every brain session gets it) and `workers` (Claude Code workers get it). In the console these are the **Available for**
checkboxes. A setup file may still list servers in the brain section's `mcp`, which ticks `brain` on them; the
`mcp_for` migration moved stored setups the same way.

**Services.** The servers for the brain are the operator's services, and both sides are told about them:

- Each brain turn's `<session>` has `services="…"`: the servers it has. `brain.session` records them as `mcp`. The prompt says a task naming one means its tools, not a web search.
- The Front's prompt names them with their `summary` ("playhead (Spotify playback)"), so it knows "is playhead
  working?" or "what can playhead do?" is the brain's.

**Open-ended.** Nothing narrows what the brain is asked. The Front answers only what it knows from the conversation
and hands over everything else: anything that needs a tool, a service, fresh information or an action, or that is
hard or long (research, writing, code, a demo). The brain decides how: by itself, or with a worker for a longer
job. Every session gets every server, workers, the shell, files and the web. The Front says it can't only for
what no one could do from a computer. (Older setups' abilities were dropped by the `no_abilities` migration; a
setup file's `abilities` section is read and ignored.)

A routine has exactly one trigger: `cron` (in the operator's zone), `subject` (with an optional `filter`) or
`state` (with a `cond`). `make brain-image` builds the image from `docker/brain.Dockerfile`: Alpine, Claude
Code, git, curl, jq and ripgrep, running as an unprivileged user in `/work`. Public copies hold no Claude Code
([container.md](container.md#adding-claude-code)).

Each live assistant (and each playground run with a brain) starts one container, removed when it stops or wisp
shuts down (Ctrl-C or SIGTERM). Containers carry the label `wisp.brain.owner=<database path>`; a wisp starting
removes the ones its database's earlier run left behind (a crash, a kill -9). Containers of another database's wisp
are left alone. `wisp serve` gives that removal 30 s: when Docker does not answer, it logs a warning and starts.

## Workers

With workers, a session **coordinates**: it calls the operator's services (MCP) itself and hands what they don't
cover (web lookups, research, writing, code, files, commands) to a **worker**, on Opus 5.5 (`claude-opus-5-5`)
unless the brain settings' `workers.model` names another model: interactive Claude Code (`claude`, not `claude -p`)
in a herdr-core terminal (go-x `herdr/core`), so the worker is the same program you would watch at your own desk.
The brain's sessions stay headless; only workers are interactive.

- **Running.** `internal/worker` drives the workers with go-x `claude/interactive`. One isolated herdr core per
  serve (`herdr/core` `Home` under `<data>/herdr`; when the data directory's path is too long for the core's
  sockets, under a private short directory in the temporary directory instead), one terminal per worker, 120×40,
  in a fresh empty directory, `<data>/work/<thread>/<worker>`: a worker clones or fetches what its job needs there
  (there are no configured repositories). The brain settings' `workers` section (rules and model) is read at each
  start, so a change in the console applies to the next worker. `wisp serve --workers=false` turns workers off.
  A core that fails to start is tried once more a second later.
- **How many.** At most `--max-workers` (`WISP_MAX_WORKERS`, default `4`; `0` is no limit) run at once, over all
  operators and the playground. Every worker that has not ended counts, also one that starts, is idle, waits for a person
  or is taken over: each holds its memory. At the limit `start_worker` starts nothing. Its error says how many run and
  what the limit is, names the session's own workers, and says what it can do: wait, stop one, try again later or do the
  work itself. The console can't start workers.
  - **After a restart** no worker is restored, and those that outlived a crash of wisp are ended before the first one
    starts, so none can be above the limit. If they can't be ended, workers stay off, with a warning in the log. The
    sessions whose workers stopped are woken to start new ones, and one that finds no room gets that error.
  - **Memory.** A worker takes about 180 MB before any work, in wisp's own container. Of 3 GB, four take 0.7 GB. With
    0.7 GB set aside for wisp, its Fronts and dreams (an estimate), about 1.6 GB is left: 400 MB for each worker's
    commands, less what is in the container's tmpfs mounts.
  - **When memory runs out** the kernel kills a worker, or the herdr core with all of them, before wisp: on Linux they run
    with an `oom_score_adj` 500 above wisp's own. The Fronts don't. When the core was killed, every later
    `start_worker` fails until wisp is restarted: nothing else starts the core again.
- **MCP servers.** A worker gets the servers ticked **Workers** (`for: [workers]`), read at each start, and only
  those (strict). Their tools are allowed (`mcp__<server>`), but their deny lists; their secrets are staged for the
  launch like the hook token, never in the terminal's environment or a settings file. A server whose secret is not
  set is left out with a warning.
- **Settings.** Rendered per job (go-x `claude/settings`, under `<data>/workers/<worker>/config`): the directory
  trusted, **auto mode** (Claude Code's classifier allows what fits the job, without its one-time notice), the
  rules every worker gets (`workers.allow`, such as `Bash(go test:*)`), its launch files protected from edits, and
  `AskUserQuestion` and plan mode denied, so a question ends the turn in plain text. What the classifier can't settle
  goes to the PermissionRequest hook. The memory files in the folders above the worker's (CLAUDE.md, CLAUDE.local.md,
  .claude/rules) are excluded (`claudeMdExcludes`): they are the server's, and their imports would wait at a dialog. The credential is the
  brain's (`CLAUDE_CODE_OAUTH_TOKEN` or `ANTHROPIC_API_KEY`) and reaches Claude Code only through the launch
  shim, never the terminal's environment or argv.
- **Toolkit.** Each worker gets the MCP server `wisp` and a CLAUDE.md (its user memory) that says what it is and
  how to report. One server is served for all workers on the hooks socket (go-x `claude/hooks` `OnMCP`) and
  relayed by `wisp hook mcp wisp`; each connection serves the worker whose hooks session opened it
  (`hooks.SessionFromContext`), so no worker can report for another. An operator's MCP server named `wisp` gives
  way to it. Its tools:
  - `report_result(text, files)`: the job's result, whole, and up to 10 files from its folder. The session wakes
    with the text and the files already kept as the operator's attachments (`f-…`) for `note`'s files; the turn
    the worker ends right after wakes nobody.
  - `ask(question)`: a fact only the operator knows. The session answers with `worker_send` or asks the operator.
  - `report_progress(text)`: a word on a long job; an item, no wake.

- **Status.** Claude Code's terminal status (OSC 7501: working, idle, blocked) and its PermissionRequest hook (go-x
  `claude/hooks`; Claude Code runs `wisp hook`, which relays to serve over a Unix socket with a per-worker token)
  become `brain.worker` items and wakes (origin `worker`) on the session that started the worker: a turn ended, a
  dialog waits, a permission is asked, the program ended. An end the session caused (`worker_stop`) wakes nobody.
  - A permission request wakes the session, which asks the operator a `high` question with no default. The hook
    waits 10 minutes for `decide_permission`; no answer means deny.
  - The 10 minutes stand still while the session has a turn that runs, waits in line or is to be retried, and start
    again after it: the operator may not have been asked yet, or their answer is on its way to the worker. An hour
    after the request it is denied in any case.
  - A session has one question open at a time, so a request that comes while another is open waits its turn: its time
    stands still too. When that question is answered or given up, the turn's envelope lists the request to be asked
    about now (`<permission>` under `<mine>`).
  - A request that wisp denies itself, because nobody decided it in time, wakes the session with the reason, which is
    also logged and kept in the item (`why`). So does one whose hook was cut: the worker may then still be at Claude
    Code's dialog, holding its place, and the session is told to look and to stop it. A worker the session is stopping
    wakes nobody.
  - **What allows a request.** Only words the operator wrote after they were asked about exactly that request, whatever
    the session makes of them. The session may deny on its own. When `decide_permission` refuses to allow, it says why
    and whether to wait, ask once more or deny.
    - `ask` names the requests its question is about (`permissions`, as `worker/request`). Only those count as asked
      and can be allowed by the answer. The others wait, and the answer to the next question takes back what an
      earlier one allowed and the session has not used. Whether the question's words fit the requests it names, wisp
      can't tell.
    - They were asked when the Front put that question into words, which the hub tells the brain, not when the session
      asked. A question the Front left out of its turn was not passed on. A question about a request stays open until the
      operator's own words come, written after that. Words they wrote before, and a task the Front hands over without a
      message of theirs, don't close it.
    - **For an operator who uses the iOS app, every question counts by place.** Questions of the app's jobs are asked
      in the app only, those of other jobs elsewhere ([ios-app.md](ios-app.md#answers-stay-in-the-app)), and earlier
      versions asked in both places. So another question can still look open where the operator writes, and a "yes" there
      may be meant for it. An operator uses the app once they
      ever sent a message from it (`Config.ByPlace`, read before each turn from the app's log, which keeps that for good):
      from the first message on, for open questions too. A turn before which it can't be read counts it as so. For everybody else words
      from any place answer, as above. By place, a question is shown only once it has arrived there, which the
      gateway says (`front.Delivery.Seen`, `Supervisor.Seen`): not one that failed or is still on its way. Words that
      are no reply answer it only when they were written after it was shown in the place they come from. All others, a
      "no" too, leave it open, as the operator may mean the question they still see there. The session is told that they don't answer it.
      The operator is told too, by a note that wisp writes itself (`Supervisor.remind`): which question is still open, and
      how to answer it. That is a reply to that note or to the question, or words where it was asked; in a call, where
      nobody can reply to a message, it says to write; for one that arrived nowhere, that only a reply counts. With such
      a note, the Front's envelope asks to name what the question is about. It goes where the job's news goes. A job of the app
      that is written to from elsewhere has its home there by then.
      **One note for each question and place:** later words from that place get none,
      also after a restart, also while the first one is on its way, and also if it never arrives. The session is told every
      time, and also whether the operator is known to have been told: until a note for that place has arrived, it isn't
      told that they were. A reply to the note
      stays one to the question when the same message is heard again after it closed.
      **The cost:** they can't answer a question asked on Telegram with a plain "yes" in the web chat or in a call any more,
      also when no other question was ever open. One that arrived nowhere, or whose arrival was lost in a stop, takes only
      a reply until it runs out. A reply to the question counts wherever it was sent. The sources of a channel are one place, and every call is
      another (`front.Catalog.Place`). In the iOS app the Quick Chat is a place and so is each topic: a question counts as shown in
      every one that shows it ([ios-app.md](ios-app.md#what-ends-where)). When its topic is deleted it is closed without an answer, as
      when it runs out, with the outcome `dropped` (`Supervisor.Withdraw`). In a call the times are compared exactly, as both are wisp's own.
    - After a question was closed without an answer, the operator's next words may be the late answer to it. That is one
      that was given up, dropped with its session, or, when it was not about a request, closed by words written before
      they were asked or by a task without words of theirs. So the first words written after they were asked it allow
      nothing, also when there were several such questions, when the Front passes one on only after it was closed, or
      when wisp restarted in between. If a question about a request was open, the session asks it once more, and the
      words after that count. A reply to the open question is not such words: it says what it answers, so it counts at
      once, and the next words without a reply may still be the late answer: they take back a yes not yet used.
    - **A reply answers only what it replies to.** A message sent as a reply (Telegram's reply) answers a question
      only when the message replied to carried that question and it is still the open one. A reply to anything else (an
      older question, another job's, a message of the assistant's that was no note, their own message, one wisp no
      longer knows) answers no question and allows no request. The open question stays open, a plain one too, and words
      sent without a reply answer it. Such a reply is not the "next words" after a given-up question
      either.
    - **Whose question a plain "yes" answers.** The Front chooses the job that words go to, and can choose the wrong
      one. So words that are no reply answer a question about a request only when no other job had a question they
      may be meant for:
      - one that was open when they were written, and was shown, or told again (by a note of wisp's, or by arriving there once more), **in the place where they
        are written** (Telegram, the web chat, the app, a call) in the hour before. After an hour, or in another
        place, it is not in the way: one unanswered question that waits a day must not cost a second "yes" all day.
        Where it isn't known in which place it arrived, the time the Front passed it on counts for every place;
      - one that ran out within the last hour with no words of the operator's since. When questions count by place, only
        where it had arrived.

      The same message given to two jobs answers at most one. Otherwise the question stays open, and one note
      (`Supervisor.whichQuestion`) names both questions. Words written after that note has arrived count, and so does a
      reply to the note or to the question. If yet another job's question is shown after the note, the next words are asked
      about once more. When questions count by place and the note arrived elsewhere than where they write, it is written
      once more for their place. The cost is one more "yes" while several jobs ask.
    - **Words written too early.** When an answer doesn't count because of when it was written (before the question
      arrived, or before words that came first), one note for each question tells the operator
      to say it again if they meant it as the answer, and a
      `brain.problem` item records it.
    - **Only the operator's own words.** A message they forwarded answers no question and allows nothing; it is
      something to read or to act on. Nor does a message in their web chat allow anything when the account that wrote it is
      not linked to them ([console.md](console.md)), an admin's included: the question stays open, one note says so
      and how to link an account of their own, and such words may still start and steer work, and answer a question that is not about a request. Both take back a
      yes not yet used, as a reply to something else does.
    - **A question that could not be delivered** anywhere, or that Telegram took and then reported as not
      sent, counts as not shown (`Supervisor.Unshown`), so only a reply, to it or to a note of wisp's that names it,
      or words after such a note arrived in a known place answer it.
    - **It can still take a yes back.** Their "no" may well be a reply to the question they just answered, which is
      closed by then. So every reply that doesn't answer the open question takes back each yes the session got and
      has not used: `decide_permission` says that words that came after it may take it back, and the session
      asks once more, also when the reply was only thanks, or a second reply to the same question ("yes", then "go
      ahead"). The reply can change the job too. The session is told (`reply="elsewhere"` on the wake and a sentence
      that explains it), so that it reads it as theirs and, where they seem to have meant an answer, asks them to send
      it as a message of its own.
    - The reply that answered the last question is the exception, one to its note saying it is still open included. The job can hear it again, after a failed start or
      when the assistant made two tasks of it, and it takes nothing back then, as long as it is still the operator's
      latest message. After other words of theirs it takes every yes back like words out of order: the job would read it
      as their last. If another question is open by then, it
      is marked as a reply to something else, and it still answers nothing. It is the same message when it has the same
      id from the gateway, replies to the same, and has the same words and time. Another message with equal words is a
      reply like any other.
    - **Words can arrive out of order.** Words that reach the job after others the operator wrote later answer no question
      about a request, and they take back each yes the session got and has not used: it would take them for their last
      word. While the question is open, what overtook them is a reply to something else, which may be their "no". The
      question stays open, and words written after that reply answer it; `decide_permission` tells the session, so that
      it can ask them to answer again. Once it is answered, the session asks once more. An ordinary answer is asked for
      twice only when an older message is slower than it, such as a voice note on Telegram still being transcribed when
      they type "yes" in the web chat, or when two messages are written within one second.
    - **Times are compared in whole seconds**, as Telegram gives no finer ones. Words written in the same second as the
      question was shown, or as words that came before them, count as the earlier ones, so the operator is asked again.
    - **Words that leave a question about a request open stay with it.** The turn that closes the question, or that
      tells the session it expired, gives them to the session again (`again="true"`), each with a sentence that says it
      came while the question was open, does not answer it, may have been given already and is not to be done again, and
      that a "no" in it still counts. So a "no" among them is next to a later "yes", also when a start or a turn failed
      or claude did not write its transcript. Turns in between don't repeat them: an order among them would be done
      again. Words that come in the same turn as the words that close the question, and that no turn had before, are
      marked too, with a shorter sentence: it does not answer the question, and a "no" in it still counts.
    - A restart forgets the order and which words were set aside: it ends the workers and their requests with them, and
      a new request needs a question of its own, which only words written after it answer. The words an expiry gives
      again are not saved. Other words that a turn still has to get are saved like any wake, those already given to
      the turn that closes a question included: after a restart they can come without the sentence, and an order among
      them can be done again.
    - **A restart gives up on the open question.** Saved words don't say which were heard before the stop, so a question
      that was open or given up when wisp stopped counts as given up at the restart: nothing written before it clears
      it. That costs the operator at most one extra question for each job at each restart: the next request is asked
      about once more. It costs nothing when no question was open or given up, when a given-up one had nothing written
      since (the next request is asked about twice anyway), or when an open one is answered after the restart by a
      message not sent as a reply. It costs the extra question when their answer was written before wisp was back, or
      is sent as a reply to the old question.
    - Nothing is allowed while a newer message of the operator waits for the session: it may take the yes back. The
      session reads it first, then decides.
    - A yes counts only while the process that got it runs. Claude Code can fail to write its transcript and still
      report a good turn, so the next process may resume without what the operator wrote last, which may have been a
      no. When a process ends, every yes is taken back: `decide_permission` says it no longer counts, and the session
      asks once more. A process ends after every turn, so a session decides in the turn their answer wakes it. It
      ends too when a turn fails and when wisp stops. Where a yes waits for a newer message of theirs to be read
      (above), the process stays for that message's turn. A question stays open through all of this.
    - Words can go with a turn that fails or a process that does not start, and they may have said no. The turn that
      follows gets them again where one follows: the rescue turn, unless the job was already finished, or a turn after
      a failed start. They were heard once and are not heard again, so they neither answer a question nor clear a
      given-up one. A yes that no process got yet, because it did not start, counts for the first one that does.
      Where the words of a failed start get no other turn, every yes is taken back.
    - Every yes is taken back too when the model may no longer have what the operator wrote within one process: when
      the session's conversation is lost and a new one begins, and before Claude Code compacts a conversation (its
      `PreCompact` hook), also in the middle of a turn.
    - A question about a request that nobody answered is not listed to be asked again: the session is told to deny it.
  - `always` is taken only when the question said so: `ask` with `always` asks for the rest of the job, and
    `permissions` has to name the requests. After any other question `decide_permission` allows the request once and says that
    `always` was not taken. With it, the yes becomes a Claude Code session rule for the rest of the job: the rule Claude Code
    suggested with the request, or the tool with the exact command.
- **Lifetime.** A live worker keeps its session open (a session ends by itself only with nothing to wait for).
  Finishing the session stops its workers, and so does shutting serve down. Each worker's description is kept in
  `<data>/workers/<worker>/worker.json`; a worker a crashed serve left running is ended and marked `lost` at the next
  start.

### Recordings

Every worker's terminal is recorded whole, from start to exit, the way SpaceMan records its runs:

- **Recorder.** serve attaches to the terminal as an observer (`herdr/core` `Attach`) and writes every byte of
  output, resizes and the exit with go-x `term/recording` (zstd segments, flushed once a second) under
  `<data>/recordings/<worker>`. The recorder never slows the worker: viewers read the recording, not the
  terminal. A broken attachment re-attaches and records a gap.
- **Live.** A `recording.Hub` fans new records out to viewers: `GET /api/v1/workers/{id}/recording/stream`
  (SSE) sends the tail first (`recording.Tail`, the last 256 KiB, with its prelude), then each record.
- **Replay.** `GET /api/v1/workers/{id}/recording` returns the records; the console plays them back with
  play/pause, speed and a seek slider (idle stretches shortened), and offers an asciicast v3 download
  (`recording.ExportAsciicast`).
- **Console.** The worker's page draws the terminal with `ghostty-web` (Ghostty's VT parser as WebAssembly), the
  same renderer as SpaceMan: watch-only unless you have taken it over (below), the font fitted to the 120 columns.
  SpaceMan's fix carries over: write a full reset (`ESC c`) before disposing a terminal, or the next one hangs.
- **Where it shows.** The worker's items (`brain.worker`) link to the recording, and the conversation that
  started it shows the worker inline: live while it runs, replay after.
- **Keeping.** Recordings are capped at 256 MiB each (`term/recording` writes a `trunc` record when one stops);
  area `workers`. They go with their conversation (`keep` in the conversations settings, see
  [console.md](console.md#conversations)), with the worker's settings and working directory.
- **API.** `GET /api/v1/workers` and `/workers/{id}` describe workers; the recording endpoints are above, and
  `/recording/asciicast` is the download.

### Takeover

An admin can take a live worker's terminal over from its page (`POST /workers/{id}/takeover`): serve attaches as a
person (`interactive.Session.Takeover`, at the terminal's own size), and what they type in the page goes to
`POST /workers/{id}/input` (keystrokes gathered for 25 ms, sent in order) and into the terminal. The output keeps
coming through the recording.

- **The brain steps back.** While a person has the terminal, `worker_send` is refused, and a turn's end does not
  wake the session. The takeover is a `brain.worker` item (`takeover`, by whom).
- **Handing back** (`POST /workers/{id}/handback`, the worker's end, or 10 minutes without input) wakes the session
  to read the screen and carry on.
- One person at a time; the worker's page shows who has it. Takeovers and handbacks are audited; the keystrokes
  are not.
