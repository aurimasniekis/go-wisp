import type { Path } from './nav'

/**
 * The configuration kinds the console edits as JSON documents (docs/console.md, "Configuration as resources"): their
 * page, a starting document for a new resource and the column that sums one up in a list.
 */
export interface KindInfo {
  kind: string
  title: string
  /** One resource's name, for buttons and dialogs. */
  noun: string
  description: string
  path: Path
  /** A starting document for a new resource; `id` is what the user typed. Absent: resources cannot be created. */
  template?: (id: string) => Record<string, unknown>
  summary: (doc: Record<string, unknown>) => string
}

const str = (v: unknown) => (typeof v === 'string' ? v : '')
const count = (v: unknown, what: string) => (Array.isArray(v) ? `${v.length} ${what}${v.length === 1 ? '' : 's'}` : '')

export const KINDS: Record<string, KindInfo> = {
  operator: {
    kind: 'operator', title: 'Operators', noun: 'operator', path: '/operators', description: 'The people Wisp works for: names, languages, zone and persona.',
    template: (id) => ({ id, name: '', call_as: '', pronouns: '', languages: ['English'], about: [], prefs: [], persona: 'default', zone: 'UTC' }),
    summary: (d) => [str(d.name), str(d.persona) && `persona ${str(d.persona)}`, str(d.zone)].filter(Boolean).join(' · '),
  },
  persona: {
    kind: 'persona', title: 'Personas', noun: 'persona', path: '/personas', description: 'Persona bundles. The persona base is the shared base personality.',
    template: (id) => ({ id, name: '', summary: '' }),
    summary: (d) => [str(d.name), str(d.summary)].filter(Boolean).join(' — '),
  },
  source: {
    kind: 'source', title: 'Sources', noun: 'source', path: '/sources', description: 'Where messages come from and go to, and each one\'s style rules.',
    template: (id) => ({ id, channel: '', summary: '', in: 'text', out: 'text', rules: { max_words: 80 }, companion: id }),
    summary: (d) => [str(d.summary), d.live ? 'live' : '', `${str(d.in)} → ${str(d.out)}`].filter(Boolean).join(' · '),
  },
  status_field: {
    kind: 'status_field', title: 'Status', noun: 'status field', path: '/status', description: 'The operator\'s status fields, their values and hints, and which sources each value avoids.',
    template: (id) => ({ name: id, doc: '', values: [{ name: '', hint: '' }] }),
    summary: (d) => [str(d.doc), count(d.values, 'value')].filter(Boolean).join(' · '),
  },
  phrase_list: {
    kind: 'phrase_list', title: 'Phrases', noun: 'phrase list', path: '/phrases', description: 'Patterns the Front checks its answers against: unsayable and register.',
    template: () => ({ phrases: [{ name: '', pattern: '' }] }),
    summary: (d) => count(d.phrases, 'phrase'),
  },
  mcp_server: {
    kind: 'mcp_server', title: 'MCP servers', noun: 'MCP server', path: '/mcp-servers',
    description: 'Servers brain sessions connect to. Values like ${NAME} come from the secrets.',
    template: () => ({ type: 'http', url: 'https://', headers: {} }),
    summary: (d) => [str(d.type), str(d.url) || str(d.command), Array.isArray(d.deny) && d.deny.length ? `denies ${d.deny.length}` : ''].filter(Boolean).join(' · '),
  },
  sso_provider: {
    kind: 'sso_provider', title: 'SSO providers', noun: 'SSO provider', path: '/sso-providers',
    description: 'OpenID Connect providers for console sign-in. Register <public-url>/api/v1/auth/sso/<id>/callback at each provider.',
    template: (id) => ({ id, label: '', issuer: 'https://', client_id: '', client_secret: '${' + id.toUpperCase().replace(/[^A-Z0-9]/g, '_') + '_CLIENT_SECRET}' }),
    summary: (d) => [str(d.label) || str(d.id), str(d.issuer)].filter(Boolean).join(' · '),
  },
  routine: {
    kind: 'routine', title: 'Routines', noun: 'routine', path: '/routines', description: 'Brain routines: a cron, event or state trigger and what to do.',
    template: (id) => ({ id, description: '', cron: '0 8 * * *' }),
    summary: (d) => [str(d.cron) || str(d.event) || str(d.state), str(d.description)].filter(Boolean).join(' — '),
  },
}

/** The settings documents (kind settings): fixed ids, edited but never created or deleted. */
export const SETTINGS = [
  { id: 'front', title: 'Front', description: 'The fast talking model, routing, retries and where notes go.' },
  { id: 'brain', title: 'Brain', description: 'The brain\'s model, image, limits, question timeouts and MCP servers.' },
  { id: 'conversations', title: 'Conversations', description: 'When conversations end: the quiet gap, per source.' },
  { id: 'memory', title: 'Memory', description: 'What the assistant remembers: on or off, the dreams\' model, when they run and what one may cost.' },
  { id: 'topics', title: 'Topics', description: 'The iOS app: how long a talk in the Quick Chat is quiet before it ends, and the model that sorts it into topics.' },
  { id: 'telegram', title: 'Telegram', description: 'The Telegram gateway: the app id and hash, who else she may answer, call timing.' },
  { id: 'sign_in', title: 'Sign-in', description: 'Who a first SSO sign-in may create an account for (jit), and whether SSO still asks for the authenticator code.' },
  { id: 'voice', title: 'Voice', description: 'Text to speech and speech to text: providers, voice, models, and what she says when one is down.' },
] as const

export type SettingsId = (typeof SETTINGS)[number]['id']

/** A JSON document for display and editing. */
export const pretty = (v: unknown) => JSON.stringify(v ?? {}, null, 2)
