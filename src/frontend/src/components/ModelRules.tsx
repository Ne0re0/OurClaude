// Shared editing widgets for the model allowlist / blocklist of users and teams.

export const MODEL_PRESETS = [
  { label: 'Mythos', pattern: 'claude-mythos-*' },
  { label: 'Fable',  pattern: 'claude-fable-*' },
]

export function parseModels(list?: string): string[] {
  return (list ?? '').split(',').map(m => m.trim().toLowerCase()).filter(Boolean)
}

export function hasPattern(list: string | undefined, pattern: string): boolean {
  return parseModels(list).includes(pattern)
}

export function togglePattern(list: string | undefined, pattern: string): string {
  const models = parseModels(list)
  return (models.includes(pattern) ? models.filter(m => m !== pattern) : [...models, pattern]).join(',')
}

const inputCls = 'w-full px-3 py-2 border border-gray-300 dark:border-gray-600 rounded-lg focus:outline-none focus:ring-2 focus:ring-brand-500 text-sm font-mono dark:bg-gray-700 dark:text-white dark:placeholder-gray-400'
const labelCls = 'block text-sm font-medium text-gray-700 dark:text-gray-300 mb-1'

export function ModelRulesFields({ allowed, blocked, onAllowed, onBlocked }: {
  allowed: string; blocked: string
  onAllowed: (v: string) => void; onBlocked: (v: string) => void
}) {
  return (
    <>
      <div>
        <label className={labelCls}>Allowed models (empty = all)</label>
        <input className={inputCls} value={allowed} onChange={e => onAllowed(e.target.value)} placeholder="e.g. claude-haiku-*,claude-sonnet-5-5" />
      </div>
      <div>
        <label className={labelCls}>Blocked models</label>
        <input className={inputCls} value={blocked} onChange={e => onBlocked(e.target.value)} placeholder="e.g. claude-mythos-*,claude-fable-*" />
        <div className="flex flex-wrap items-center gap-2 mt-2">
          {MODEL_PRESETS.map(p => {
            const on = hasPattern(blocked, p.pattern)
            return (
              <button
                key={p.pattern} type="button" aria-pressed={on}
                onClick={() => onBlocked(togglePattern(blocked, p.pattern))}
                className={`text-xs px-2.5 py-1 rounded-full border ${on
                  ? 'bg-red-50 border-red-300 text-red-700 dark:bg-red-900/30 dark:border-red-700 dark:text-red-300'
                  : 'border-gray-300 text-gray-600 hover:bg-gray-50 dark:border-gray-600 dark:text-gray-300 dark:hover:bg-gray-700'}`}
              >
                {on ? `${p.label} blocked` : `Block ${p.label}`}
              </button>
            )
          })}
          <span className="text-xs text-gray-400 dark:text-gray-500">Comma-separated, * is a wildcard. Blocked wins over allowed.</span>
        </div>
      </div>
    </>
  )
}

export function ModelChips({ list, tone }: { list?: string; tone: 'allow' | 'block' }) {
  const cls = tone === 'block'
    ? 'bg-red-50 text-red-700 dark:bg-red-900/30 dark:text-red-300'
    : 'bg-green-50 text-green-700 dark:bg-green-900/30 dark:text-green-300'
  return (
    <div className="flex flex-wrap gap-1.5">
      {parseModels(list).map(m => (
        <span key={m} className={`text-xs font-mono px-2 py-0.5 rounded ${cls}`}>{m}</span>
      ))}
    </div>
  )
}
