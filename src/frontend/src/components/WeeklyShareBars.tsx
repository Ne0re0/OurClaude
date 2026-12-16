// Shared display of a weekly-share standing: one bar per Claude account.
import { WeeklyShare } from '../lib/api'

export function resetsIn(iso?: string) {
  if (!iso) return ''
  const hours = Math.max(0, (new Date(iso).getTime() - Date.now()) / 3_600_000)
  return hours >= 48 ? `resets in ${Math.round(hours / 24)} days` : `resets in ${Math.max(1, Math.round(hours))} h`
}

// fmtPct keeps one decimal at most: 6.666… -> "6.7", 20 -> "20".
export function fmtPct(v: number) {
  return String(Math.round(v * 10) / 10)
}

export function ShareBar({ used, limit, label }: { used: number; limit: number; label: string }) {
  const reached = limit > 0 && used >= limit
  const scale = limit > 0 ? limit : 100
  return (
    <div className="h-2 rounded-full bg-gray-100 dark:bg-gray-700 overflow-hidden" role="progressbar"
         aria-valuenow={Math.round(used)} aria-valuemin={0} aria-valuemax={Math.round(scale)} aria-label={label}>
      <div className={`h-full rounded-full ${reached ? 'bg-red-500' : 'bg-brand-500'}`} style={{ width: `${Math.min(100, (used / scale) * 100)}%` }} />
    </div>
  )
}

// AccountShareRows lists each account with how much of its week the group has
// used against `limit` (0 = no limit, bars then show the share of the whole week).
export function AccountShareRows({ shares, limit, empty }: { shares: WeeklyShare[]; limit: number; empty: string }) {
  if (shares.length === 0) {
    return <p className="text-sm text-gray-400 dark:text-gray-500">{empty}</p>
  }
  return (
    <div className="space-y-3">
      {shares.map(s => {
        const reached = limit > 0 && s.known && s.used_pct >= limit
        return (
          <div key={s.account_id}>
            <div className="flex items-baseline justify-between gap-3 text-sm">
              <span className="font-medium text-gray-900 dark:text-white">{s.account_name}</span>
              <span className="text-xs text-gray-500 dark:text-gray-400 text-right">
                {!s.known
                  ? 'no quota reading yet — not limited'
                  : <>
                      <span className={reached ? 'font-semibold text-red-600 dark:text-red-400' : 'font-semibold text-gray-700 dark:text-gray-200'}>{fmtPct(s.used_pct)}%</span>
                      {limit > 0 && <> of {fmtPct(limit)}%</>}
                      {reached && <> — limit reached</>}
                      <> &middot; account at {s.weekly_pct}% &middot; {resetsIn(s.resets_at)}</>
                    </>}
              </span>
            </div>
            <div className="mt-1.5"><ShareBar used={s.known ? s.used_pct : 0} limit={limit} label={`${s.account_name} weekly share`} /></div>
          </div>
        )
      })}
    </div>
  )
}
