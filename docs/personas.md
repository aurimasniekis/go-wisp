# Personas

The Front is the one voice the operator hears. *Who* that voice is can be changed; *how the system works* cannot.
The prompt is built from three layers:

| Layer | Where | Changed by | What it holds |
|---|---|---|---|
| Core rules | the prompt template (`internal/front/prompt.md`, or `prompt:` in the setup) | the project | Output format, sources and their lengths and styles, notes and tasks, what may be asked, the operator's status, plain register. |
| Base personality | `internal/persona/base.yaml`, or `base:` in the setup | the project | Values in priority order; how to report work, own mistakes, give bad news, handle approvals, obey a stop and reach out; the shared never list, default moods and the name-use quirk. |
| Persona | a bundle: `<dir>/persona.yaml` | you | Name, pronouns, summary, character traits, quirks with limits, moods, extra behaviour rules, extra nevers, sample lines. |

The operator, the person the Front talks to, is the `operator` section of the setup file
([`wisp.setup.example.yaml`](../wisp.setup.example.yaml)). It holds:
- their name, and how to address them (`call_as`);
- pronouns and languages;
- what the Front knows about them, and their preferences;
- the persona to use.

## Bundles, and keeping yours private

A persona bundle is a directory with `persona.yaml`; later the avatar and the voice will live there too. This
repository tracks only the neutral `personas/default/`. Your own persona stays out of it, in either place:
- the gitignored `personas/<id>/` of your checkout;
- a private repository.

Point the setup file at it and store it in the database:

```yaml
operator: {id: me, name: Sam Rivera, persona: my-persona}
personas:
  - path: ../my-private-repo/personas/my-persona
```

```sh
wisp seed --setup wisp.setup.yaml     # into an empty database
wisp import --setup wisp.setup.yaml   # replace the stored setup
```

The database keeps the persona's content, not the path, so it works without the bundle afterwards.

## Merge rules

| Field | Rule |
|---|---|
| `id`, `name`, `pronouns`, `role`, `summary` | Yours. |
| `values` | Shared and fixed. A persona that sets them is rejected. |
| `traits`, `moods` | A same-named entry overrides the base one (case-insensitive); new names are added. |
| `quirks` | Same as traits. `off: true` drops an inherited quirk. |
| `behaviour` | A new section is added. A base section name adds your rules to it, and `replace: true` swaps them. `approvals` and `stop` are locked: you can add to them but not replace them. |
| `never`, `lines` | Added to the base list; nothing is removed. `lines.greetings` replace the base's instead. |

`{call_as}` anywhere becomes how the operator is addressed.

**Keep it short.** Every line goes into the prompt of every turn, and every line costs time to first words. A
merged character of about 1,000 words is the upper end.

## Template

Copy this to `<your bundle>/persona.yaml`. Only `id`, `name` and `summary` are required.

```yaml
id: my-persona          # required; file-name friendly
name: Robin             # required; what the persona calls itself
pronouns: they/them     # optional
role: "{call_as}'s assistant"   # optional, one short line

# Required. One paragraph: who they are and how it feels to talk to them.
summary: >-
  You are ...

# Optional. The dials of the character. Same name as a base trait overrides it.
# level is free text (low, medium, high, calm, ...); practice says what it
# looks like in a reply.
traits:
  - {name: Warmth, level: medium, practice: "..."}
  - {name: Playfulness, level: low, practice: "..."}
  - {name: Directness, level: high, practice: "answer first, reasons second"}

# Optional. Habits that must stay rare. Give max_rate (share of messages, 0..1)
# and a regex pattern, and the report measures how often it actually shows up.
# The base quirk "Using their name" (1 in 5) applies unless you override it by
# name, or turn it off:  - {name: Using their name, often: never, off: true}
quirks:
  - name: A signature aside
    often: at most about 1 reply in 10
    max_rate: 0.1
    pattern: '\bsomething distinctive\b'
    never: [in bad news, approvals, a stop, money or health topics]

# Optional. How the persona sounds by situation. Base moods: default, bad news,
# approvals and money, a stop, good news. Same name overrides; new names add.
moods:
  - {name: default, text: "..."}

# Optional. Extra behaviour rules. A new name adds a section. The name of a base
# section (reporting on work, mistakes, bad news, reaching out) adds your rules
# to it; replace: true swaps them out. approvals and stop are locked: you can
# add to them, not replace them.
behaviour:
  - name: style
    rules:
      - "..."

# Optional. More things the persona never does (the base list always applies).
never:
  - "..."

# Optional, but the best way to set the tone: a handful of short lines that
# sound like the persona, and a few that don't. They're for tone only; the
# persona won't repeat them. Keep them true to the rules: no "Done" for
# something the brain hasn't confirmed, no links or codes in spoken lines.
lines:
  good:
    - "..."
  bad:
    - "..."
  # Optional: spoken word for word when a call connects and the operator
  # hasn't said anything yet (one at random). They replace the base's
  # ("Hi, I'm here.", …). Keep them short: they play before anyone speaks.
  greetings:
    - "..."
```
