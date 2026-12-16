import { useState } from 'react'
import { useParams, useNavigate, Link } from 'react-router-dom'
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query'
import { teamsApi, usersApi, accountsApi, Team, User, TeamWeeklyShare } from '../lib/api'
import { ArrowLeft, Users, Pencil, Trash2, DollarSign, Hash, ShieldBan, UserPlus, UserMinus, Gauge } from 'lucide-react'
import { useToast } from './ToastProvider'
import { ModelRulesFields, ModelChips, MODEL_PRESETS, hasPattern, togglePattern, parseModels } from './ModelRules'
import { ShareBar, fmtPct, resetsIn } from './WeeklyShareBars'

function fmtTokens(n: number) {
  if (n >= 1_000_000) return (n / 1_000_000).toFixed(1) + 'M'
  if (n >= 1_000) return (n / 1_000).toFixed(0) + 'K'
  return String(n)
}

function TeamModal({ team, onClose }: { team: Team; onClose: () => void }) {
  const [name, setName] = useState(team.name)
  const [budget, setBudget] = useState(String(team.monthly_budget_usd))
  const [quota, setQuota] = useState(String(team.monthly_token_quota))
  const [allowed, setAllowed] = useState(team.allowed_models ?? '')
  const [blocked, setBlocked] = useState(team.blocked_models ?? '')
  const [error, setError] = useState('')
  const qc = useQueryClient()

  const mutation = useMutation({
    mutationFn: () => teamsApi.update(team.id, {
      name,
      ...(budget ? { monthly_budget_usd: Number(budget) } : {}),
      ...(quota ? { monthly_token_quota: Number(quota) } : {}),
      allowed_models: allowed,
      blocked_models: blocked,
    }),
    onSuccess: () => { qc.invalidateQueries({ queryKey: ['teams'] }); qc.invalidateQueries({ queryKey: ['team', team.id] }); onClose() },
    onError: (e: Error) => setError(e.message),
  })

  return (
    <div className="fixed inset-0 bg-black/50 flex items-center justify-center z-50 p-4">
      <div className="bg-white dark:bg-gray-800 rounded-2xl p-6 w-full max-w-md shadow-2xl max-h-[90dvh] overflow-y-auto">
        <h2 className="text-lg font-semibold mb-5 dark:text-white">Edit Team</h2>
        <div className="space-y-4">
          <div>
            <label className="block text-sm font-medium text-gray-700 dark:text-gray-300 mb-1">Name</label>
            <input
              className="w-full px-3 py-2 border border-gray-300 dark:border-gray-600 rounded-lg focus:outline-none focus:ring-2 focus:ring-brand-500 text-sm dark:bg-gray-700 dark:text-white dark:placeholder-gray-400"
              value={name} onChange={e => setName(e.target.value)} placeholder="Engineering"
            />
          </div>
          <div className="grid grid-cols-2 gap-3">
            <div>
              <label className="block text-sm font-medium text-gray-700 dark:text-gray-300 mb-1">Monthly budget (USD)</label>
              <input type="number" min="0" step="0.01"
                className="w-full px-3 py-2 border border-gray-300 dark:border-gray-600 rounded-lg focus:outline-none focus:ring-2 focus:ring-brand-500 text-sm dark:bg-gray-700 dark:text-white dark:placeholder-gray-400"
                value={budget} onChange={e => setBudget(e.target.value)} placeholder="0 = unlimited"
              />
            </div>
            <div>
              <label className="block text-sm font-medium text-gray-700 dark:text-gray-300 mb-1">Monthly token quota</label>
              <input type="number" min="0"
                className="w-full px-3 py-2 border border-gray-300 dark:border-gray-600 rounded-lg focus:outline-none focus:ring-2 focus:ring-brand-500 text-sm dark:bg-gray-700 dark:text-white dark:placeholder-gray-400"
                value={quota} onChange={e => setQuota(e.target.value)} placeholder="0 = unlimited"
              />
            </div>
          </div>
          <ModelRulesFields allowed={allowed} blocked={blocked} onAllowed={setAllowed} onBlocked={setBlocked} />
          {error && <p className="text-sm text-red-600">{error}</p>}
        </div>
        <div className="flex gap-3 mt-6">
          <button onClick={onClose} className="flex-1 px-4 py-2 border border-gray-300 dark:border-gray-600 rounded-lg text-sm hover:bg-gray-50 dark:hover:bg-gray-700 dark:text-gray-300">
            Cancel
          </button>
          <button
            onClick={() => mutation.mutate()}
            disabled={!name || mutation.isPending}
            className="flex-1 px-4 py-2 bg-brand-500 text-white rounded-lg text-sm hover:bg-brand-600 disabled:opacity-50"
          >
            {mutation.isPending ? 'Saving...' : 'Save'}
          </button>
        </div>
      </div>
    </div>
  )
}

// WeeklyShareCard sets the team's cap on each account's weekly quota and shows
// where the team and its members stand against it.
function WeeklyShareCard({ team }: { team: Team }) {
  const qc = useQueryClient()
  const toast = useToast()
  const [pct, setPct] = useState(String(team.weekly_share_pct ?? 0))
  const [split, setSplit] = useState(team.weekly_share_split ?? false)
  const next = Number(pct)
  const valid = pct !== '' && Number.isInteger(next) && next >= 0 && next <= 100
  const dirty = next !== (team.weekly_share_pct ?? 0) || split !== (team.weekly_share_split ?? false)

  const { data: report } = useQuery<TeamWeeklyShare>({
    queryKey: ['team-share', team.id],
    queryFn: () => teamsApi.weeklyShare(team.id),
  })

  const save = useMutation({
    mutationFn: () => teamsApi.update(team.id, { weekly_share_pct: next, weekly_share_split: split }),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ['teams'] })
      qc.invalidateQueries({ queryKey: ['team-share', team.id] })
      toast(next > 0 ? `Weekly share set to ${next}%${split ? ', split equally' : ''}` : 'Weekly share limit removed', true)
    },
    onError: (e: Error) => toast(e.message, false),
  })

  const members = report?.member_count ?? team.member_count
  const limit = team.weekly_share_pct ?? 0
  const isSplit = team.weekly_share_split ?? false
  const perMember = isSplit && members > 0 ? limit / members : limit

  return (
    <div className="bg-white dark:bg-gray-800 rounded-xl border border-gray-200 dark:border-gray-700 p-5 space-y-4">
      <div className="flex items-start justify-between flex-wrap gap-4">
        <div className="max-w-xl">
          <h2 className="font-semibold text-gray-900 dark:text-white text-sm flex items-center gap-2"><Gauge className="w-4 h-4 text-gray-500 dark:text-gray-400" />Weekly share per account</h2>
          <p className="text-xs text-gray-400 dark:text-gray-500 mt-1">
            {limit === 0
              ? "No limit. Set a percentage to cap the team's part of each Claude account's weekly quota."
              : isSplit
                ? members > 0
                  ? `Split equally: each of the ${members} members may take ${fmtPct(perMember)}% of each account's week, counted on their own usage. It shrinks as members join.`
                  : 'Split equally between members once the team has some.'
                : `One shared pot: the team's members together may take ${limit}% of each account's week.`}
          </p>
        </div>
        <div className="flex flex-col items-end gap-2">
          <div className="flex items-center gap-2">
            <label htmlFor="team-weekly-share" className="text-xs text-gray-500 dark:text-gray-400">Team limit</label>
            <input
              id="team-weekly-share" type="number" min="0" max="100" step="1"
              className="w-20 px-2 py-1.5 border border-gray-300 dark:border-gray-600 rounded-lg focus:outline-none focus:ring-2 focus:ring-brand-500 text-sm dark:bg-gray-700 dark:text-white"
              value={pct} onChange={e => setPct(e.target.value)}
            />
            <span className="text-sm text-gray-500 dark:text-gray-400">%</span>
            <button
              onClick={() => save.mutate()} disabled={!valid || !dirty || save.isPending}
              className="px-3 py-1.5 bg-brand-500 text-white rounded-lg text-sm hover:bg-brand-600 disabled:opacity-50"
            >
              Save
            </button>
          </div>
          <label className="flex items-center gap-2 text-sm text-gray-700 dark:text-gray-300 cursor-pointer">
            <input type="checkbox" checked={split} onChange={e => setSplit(e.target.checked)} className="w-4 h-4 text-brand-500 rounded" />
            Split equally between users of the team
          </label>
        </div>
      </div>

      {!report ? null : report.accounts.length === 0 ? (
        <p className="text-sm text-gray-400 dark:text-gray-500">No Claude account in the members' pools.</p>
      ) : (
        <div className="space-y-4">
          {report.accounts.map(a => (
            <div key={a.account_id}>
              <div className="flex items-baseline justify-between gap-3 text-sm">
                <span className="font-medium text-gray-900 dark:text-white">{a.account_name}</span>
                <span className="text-xs text-gray-500 dark:text-gray-400 text-right">
                  {!a.known ? 'no quota reading yet — not limited' : <>team {fmtPct(a.used_pct)}% &middot; account at {a.weekly_pct}% &middot; {resetsIn(a.resets_at)}</>}
                </span>
              </div>
              {isSplit ? (
                <div className="mt-2 space-y-2">
                  {a.members.length === 0
                    ? <p className="text-xs text-gray-400">No members.</p>
                    : a.members.map(m => {
                        const reached = a.known && perMember > 0 && m.used_pct >= perMember
                        return (
                          <div key={m.user_id} className="grid grid-cols-[7rem_1fr_9rem] items-center gap-3 text-xs">
                            <span className="truncate text-gray-700 dark:text-gray-300">{m.name}</span>
                            <ShareBar used={a.known ? m.used_pct : 0} limit={perMember} label={`${m.name} on ${a.account_name}`} />
                            <span className={reached ? 'text-red-600 dark:text-red-400 font-semibold' : 'text-gray-500 dark:text-gray-400'}>
                              {fmtPct(m.used_pct)}%{perMember > 0 && <> of {fmtPct(perMember)}%</>}{reached && ' — reached'}
                            </span>
                          </div>
                        )
                      })}
                </div>
              ) : (
                <>
                  <div className="mt-1.5"><ShareBar used={a.known ? a.used_pct : 0} limit={limit} label={`${team.name} on ${a.account_name}`} /></div>
                  {a.members.length > 0 && (
                    <p className="text-xs text-gray-400 dark:text-gray-500 mt-1.5">
                      {a.members.map(m => `${m.name} ${fmtPct(m.used_pct)}%`).join(' · ')}
                    </p>
                  )}
                </>
              )}
            </div>
          ))}
        </div>
      )}
      <p className="text-xs text-gray-400 dark:text-gray-500">Estimated: each account's weekly usage is attributed to users by the cost of what they sent through it. Usage made on an account outside this proxy is spread the same way. A user's own limit and other teams' limits also apply; the tightest decides.</p>
    </div>
  )
}

function LinkedAccountsCard({ team }: { team: Team }) {
  const qc = useQueryClient()
  const toast = useToast()
  const { data: detail } = useQuery({ queryKey: ['team', team.id], queryFn: () => teamsApi.get(team.id) })
  const { data: accounts = [] } = useQuery({ queryKey: ['accounts'], queryFn: accountsApi.list })
  const linked = detail?.accounts ?? []
  const linkedIds = linked.map(a => a.id)
  const save = useMutation({
    mutationFn: (ids: number[]) => teamsApi.setAccounts(team.id, ids),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ['team', team.id] })
      qc.invalidateQueries({ queryKey: ['team-share', team.id] })
      qc.invalidateQueries({ queryKey: ['quota-consumers'] })
      toast('Linked accounts updated', true)
    },
    onError: (e: Error) => toast(e.message, false),
  })
  const available = accounts.filter(a => !linkedIds.includes(a.id))
  const [pick, setPick] = useState('')
  return (
    <div className="bg-white dark:bg-gray-800 rounded-xl border border-gray-200 dark:border-gray-700 p-5">
      <h2 className="text-sm font-semibold text-gray-900 dark:text-white mb-1">Linked Anthropic accounts</h2>
      <p className="text-xs text-gray-500 dark:text-gray-400 mb-3">
        Members can use these accounts on top of their pools, and they are tried first (a dedicated account that is exhausted hands over to the pools).
      </p>
      <div className="flex flex-wrap gap-2 mb-3">
        {linked.length === 0 && <span className="text-xs text-gray-400">None linked.</span>}
        {linked.map(a => (
          <span key={a.id} className="inline-flex items-center gap-1.5 px-2 py-1 bg-gray-100 dark:bg-gray-700 rounded text-xs text-gray-700 dark:text-gray-200">
            <Link to={`/accounts/${a.id}`} className="hover:underline">{a.name}</Link>
            <span className="text-gray-400">{a.status}</span>
            <button aria-label={`Unlink ${a.name}`} disabled={save.isPending} onClick={() => save.mutate(linkedIds.filter(i => i !== a.id))}
              className="text-gray-400 hover:text-red-500">×</button>
          </span>
        ))}
      </div>
      {available.length > 0 && (
        <div className="flex items-center gap-2">
          <select aria-label="Account to link" value={pick} onChange={e => setPick(e.target.value)}
            className="px-2 py-1.5 text-sm border border-gray-300 dark:border-gray-600 rounded-lg bg-white dark:bg-gray-700 text-gray-900 dark:text-white">
            <option value="">Select an account…</option>
            {available.map(a => <option key={a.id} value={a.id}>{a.name}</option>)}
          </select>
          <button disabled={!pick || save.isPending} onClick={() => { save.mutate([...linkedIds, Number(pick)]); setPick('') }}
            className="px-3 py-1.5 bg-brand-500 text-white rounded-lg text-sm hover:bg-brand-600 disabled:opacity-50">Link</button>
        </div>
      )}
    </div>
  )
}

function ConfirmModal({ title, message, confirmLabel, onConfirm, onCancel, danger }: {
  title: string; message: string; confirmLabel?: string
  onConfirm: () => void; onCancel: () => void; danger?: boolean
}) {
  return (
    <div className="fixed inset-0 bg-black/50 flex items-center justify-center z-50 p-4">
      <div className="bg-white dark:bg-gray-800 rounded-2xl p-6 w-full max-w-sm shadow-2xl max-h-[90dvh] overflow-y-auto">
        <h3 className="text-lg font-semibold dark:text-white mb-2">{title}</h3>
        <p className="text-sm text-gray-500 dark:text-gray-400 mb-6">{message}</p>
        <div className="flex gap-3">
          <button onClick={onCancel} className="flex-1 px-4 py-2 border border-gray-300 dark:border-gray-600 rounded-lg text-sm hover:bg-gray-50 dark:hover:bg-gray-700 dark:text-gray-300">Cancel</button>
          <button onClick={onConfirm} className={`flex-1 px-4 py-2 text-white rounded-lg text-sm ${danger ? 'bg-red-500 hover:bg-red-600' : 'bg-brand-500 hover:bg-brand-600'}`}>
            {confirmLabel ?? 'Confirm'}
          </button>
        </div>
      </div>
    </div>
  )
}

export default function TeamDetail() {
  const { id } = useParams<{ id: string }>()
  const navigate = useNavigate()
  const qc = useQueryClient()
  const toast = useToast()
  const teamId = Number(id)

  const [showEdit, setShowEdit] = useState(false)
  const [showDelete, setShowDelete] = useState(false)
  const [toAdd, setToAdd] = useState<number[]>([])

  const { data: teams = [], isLoading: teamsLoading } = useQuery({
    queryKey: ['teams'],
    queryFn: teamsApi.list,
  })

  const { data: allUsers = [], isLoading: usersLoading } = useQuery({
    queryKey: ['users'],
    queryFn: usersApi.list,
    enabled: !!teamId,
  })

  const team = teams.find((t: Team) => t.id === teamId)
  const inTeam = (u: User) => (u.teams ?? []).some(t => t.id === teamId)
  const members = allUsers.filter(inTeam)
  const candidates = allUsers.filter((u: User) => !inTeam(u))

  const refresh = () => {
    qc.invalidateQueries({ queryKey: ['teams'] })
    qc.invalidateQueries({ queryKey: ['users'] })
    qc.invalidateQueries({ queryKey: ['team-share', teamId] })
  }

  const blockMutation = useMutation({
    mutationFn: (blocked: string) => teamsApi.update(teamId, { blocked_models: blocked }),
    onSuccess: () => { refresh(); toast('Model rules updated', true) },
    onError: (e: Error) => toast(e.message, false),
  })

  const addMutation = useMutation({
    mutationFn: (ids: number[]) => teamsApi.addMembers(teamId, ids),
    onSuccess: (_t, ids) => { refresh(); setToAdd([]); toast(`${ids.length} member${ids.length !== 1 ? 's' : ''} added`, true) },
    onError: (e: Error) => toast(e.message, false),
  })

  const removeMutation = useMutation({
    mutationFn: (userId: number) => teamsApi.removeMember(teamId, userId),
    onSuccess: () => { refresh(); toast('Member removed', true) },
    onError: (e: Error) => toast(e.message, false),
  })

  const deleteMutation = useMutation({
    mutationFn: () => teamsApi.delete(teamId),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ['teams'] })
      toast('Team deleted!', true)
      navigate('/teams')
    },
    onError: (e: Error) => toast(e.message, false),
  })

  if (teamsLoading) {
    return (
      <div className="flex items-center justify-center py-20">
        <div className="animate-spin rounded-full h-8 w-8 border-b-2 border-brand-500" />
      </div>
    )
  }

  if (!team) {
    return (
      <div className="text-center py-20">
        <p className="text-gray-500 dark:text-gray-400">Team not found.</p>
        <button onClick={() => navigate('/teams')} className="mt-4 text-brand-500 hover:underline text-sm">Back to teams</button>
      </div>
    )
  }

  return (
    <div className="space-y-6">
      {/* Header */}
      <div className="flex items-start gap-4">
        <button
          onClick={() => navigate('/teams')}
          className="mt-1 p-1.5 text-gray-400 hover:text-gray-600 dark:hover:text-gray-300 hover:bg-gray-100 dark:hover:bg-gray-800 rounded-lg transition-colors"
        >
          <ArrowLeft className="w-5 h-5" />
        </button>
        <div className="flex-1">
          <h1 className="text-2xl font-bold text-gray-900 dark:text-white">{team.name}</h1>
          <div className="flex items-center gap-4 mt-2 text-xs text-gray-400 dark:text-gray-500">
            <span>Created {new Date(team.created_at).toLocaleDateString()}</span>
          </div>
        </div>
        <div className="flex items-center gap-2">
          <button
            onClick={() => setShowEdit(true)}
            className="flex items-center gap-2 px-3 py-1.5 text-sm text-gray-600 dark:text-gray-300 border border-gray-300 dark:border-gray-600 rounded-lg hover:bg-gray-50 dark:hover:bg-gray-700"
          >
            <Pencil className="w-4 h-4" />
            Edit
          </button>
          <button
            onClick={() => setShowDelete(true)}
            className="flex items-center gap-2 px-3 py-1.5 text-sm text-red-600 border border-red-300 dark:border-red-600 rounded-lg hover:bg-red-50 dark:hover:bg-red-900/20"
          >
            <Trash2 className="w-4 h-4" />
            Delete
          </button>
        </div>
      </div>

      {/* Budget & Quota info */}
      <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
        <div className="bg-white dark:bg-gray-800 rounded-xl border border-gray-200 dark:border-gray-700 p-5">
          <div className="flex items-center gap-2 mb-3">
            <DollarSign className="w-4 h-4 text-gray-500 dark:text-gray-400" />
            <p className="text-xs font-medium text-gray-500 dark:text-gray-400 uppercase tracking-wide">Monthly Budget</p>
          </div>
          <p className="text-2xl font-bold text-gray-900 dark:text-white">
            {team.monthly_budget_usd > 0 ? `$${team.monthly_budget_usd.toFixed(2)}` : 'Unlimited'}
          </p>
        </div>
        <div className="bg-white dark:bg-gray-800 rounded-xl border border-gray-200 dark:border-gray-700 p-5">
          <div className="flex items-center gap-2 mb-3">
            <Hash className="w-4 h-4 text-gray-500 dark:text-gray-400" />
            <p className="text-xs font-medium text-gray-500 dark:text-gray-400 uppercase tracking-wide">Monthly Token Quota</p>
          </div>
          <p className="text-2xl font-bold text-gray-900 dark:text-white">
            {team.monthly_token_quota > 0 ? fmtTokens(team.monthly_token_quota) : 'Unlimited'}
          </p>
        </div>
      </div>

      <LinkedAccountsCard team={team} />

      <WeeklyShareCard key={`${team.weekly_share_pct}-${team.weekly_share_split}`} team={team} />

      {/* Model access */}
      <div className="bg-white dark:bg-gray-800 rounded-xl border border-gray-200 dark:border-gray-700 p-5 space-y-4">
        <div className="flex items-center justify-between flex-wrap gap-3">
          <div className="flex items-center gap-2">
            <ShieldBan className="w-4 h-4 text-gray-500 dark:text-gray-400" />
            <h2 className="font-semibold text-gray-900 dark:text-white text-sm">Model access</h2>
          </div>
          <div className="flex flex-wrap gap-2">
            {MODEL_PRESETS.map(p => {
              const on = hasPattern(team.blocked_models, p.pattern)
              return (
                <button
                  key={p.pattern} aria-pressed={on} disabled={blockMutation.isPending}
                  onClick={() => blockMutation.mutate(togglePattern(team.blocked_models, p.pattern))}
                  className={`px-3 py-1.5 text-sm rounded-lg border disabled:opacity-50 ${on
                    ? 'bg-red-500 border-red-500 text-white hover:bg-red-600'
                    : 'border-gray-300 text-gray-600 hover:bg-gray-50 dark:border-gray-600 dark:text-gray-300 dark:hover:bg-gray-700'}`}
                >
                  {on ? `${p.label} blocked — restore` : `Block ${p.label}`}
                </button>
              )
            })}
          </div>
        </div>
        {parseModels(team.allowed_models).length === 0 && parseModels(team.blocked_models).length === 0 ? (
          <p className="text-sm text-gray-500 dark:text-gray-400">No restriction: members can use every model their own settings and pools allow.</p>
        ) : (
          <div className="space-y-3">
            {parseModels(team.allowed_models).length > 0 && (
              <div>
                <p className="text-xs font-medium text-gray-500 dark:text-gray-400 uppercase mb-1.5">Only these models</p>
                <ModelChips list={team.allowed_models} tone="allow" />
              </div>
            )}
            {parseModels(team.blocked_models).length > 0 && (
              <div>
                <p className="text-xs font-medium text-gray-500 dark:text-gray-400 uppercase mb-1.5">Blocked</p>
                <ModelChips list={team.blocked_models} tone="block" />
              </div>
            )}
          </div>
        )}
        <p className="text-xs text-gray-400 dark:text-gray-500">Applies to every member immediately, on top of their own rules. Use Edit for a custom list.</p>
      </div>

      {/* Members */}
      <div className="bg-white dark:bg-gray-800 rounded-xl border border-gray-200 dark:border-gray-700 overflow-hidden">
        <div className="px-5 py-4 border-b border-gray-100 dark:border-gray-700 flex items-center gap-2">
          <Users className="w-4 h-4 text-gray-500 dark:text-gray-400" />
          <h2 className="font-semibold text-gray-900 dark:text-white text-sm">
            {usersLoading ? '...' : members.length} Member{members.length !== 1 ? 's' : ''}
          </h2>
        </div>
        <div className="px-5 py-4 border-b border-gray-100 dark:border-gray-700">
          <p className="text-xs font-medium text-gray-500 dark:text-gray-400 uppercase mb-2">Add members</p>
          {candidates.length === 0 ? (
            <p className="text-sm text-gray-400 dark:text-gray-500">Every user is already in this team.</p>
          ) : (
            <div className="flex flex-wrap items-center gap-2">
              {candidates.map((u: User) => {
                const picked = toAdd.includes(u.id)
                const others = (u.teams ?? []).map(t => t.name).join(', ')
                return (
                  <button
                    key={u.id} aria-pressed={picked}
                    onClick={() => setToAdd(picked ? toAdd.filter(x => x !== u.id) : [...toAdd, u.id])}
                    title={others ? `Also in ${others}` : undefined}
                    className={`text-sm px-3 py-1 rounded-full border ${picked
                      ? 'bg-brand-500 border-brand-500 text-white'
                      : 'border-gray-300 text-gray-700 hover:bg-gray-50 dark:border-gray-600 dark:text-gray-300 dark:hover:bg-gray-700'}`}
                  >
                    {u.name}
                  </button>
                )
              })}
              <button
                onClick={() => addMutation.mutate(toAdd)}
                disabled={toAdd.length === 0 || addMutation.isPending}
                className="flex items-center gap-1.5 px-3 py-1.5 bg-brand-500 text-white rounded-lg text-sm hover:bg-brand-600 disabled:opacity-50"
              >
                <UserPlus className="w-4 h-4" />
                {toAdd.length > 0 ? `Add ${toAdd.length}` : 'Add'}
              </button>
            </div>
          )}
        </div>
        {members.length === 0 ? (
          <div className="px-5 py-8 text-center text-gray-400 dark:text-gray-500 text-sm">No members in this team.</div>
        ) : (
          <div className="table-scroll"><table className="w-full text-sm">
            <thead className="bg-gray-50 dark:bg-gray-700/50 text-xs text-gray-500 dark:text-gray-400 uppercase">
              <tr>
                <th className="px-5 py-2.5 text-left">Name</th>
                <th className="px-5 py-2.5 text-left">Status</th>
                <th className="px-5 py-2.5 text-left">Daily Quota</th>
                <th className="px-5 py-2.5 text-left">Monthly Quota</th>
                <th className="px-5 py-2.5 text-left">Created</th>
                <th className="px-5 py-2.5 text-right">Remove</th>
              </tr>
            </thead>
            <tbody>
              {members.map((u: User) => (
                <tr key={u.id} className="border-b border-gray-100 dark:border-gray-700 hover:bg-gray-50 dark:hover:bg-gray-800">
                  <td className="px-5 py-3 font-medium text-gray-900 dark:text-white">
                    <Link to={'/users/' + u.id} className="hover:text-brand-500 hover:underline">{u.name}</Link>
                  </td>
                  <td className="px-5 py-3">
                    <span className={`text-xs px-2 py-0.5 rounded-full font-medium ${u.active ? 'bg-green-100 text-green-700' : 'bg-gray-100 text-gray-500'}`}>
                      {u.active ? 'Active' : 'Disabled'}
                    </span>
                  </td>
                  <td className="px-5 py-3 text-gray-500 dark:text-gray-400 text-xs">{u.daily_token_quota ? fmtTokens(u.daily_token_quota) : 'Unlimited'}</td>
                  <td className="px-5 py-3 text-gray-500 dark:text-gray-400 text-xs">{u.monthly_token_quota ? fmtTokens(u.monthly_token_quota) : 'Unlimited'}</td>
                  <td className="px-5 py-3 text-gray-400 dark:text-gray-500 text-xs">{new Date(u.created_at).toLocaleDateString()}</td>
                  <td className="px-5 py-3 text-right">
                    <button
                      onClick={() => removeMutation.mutate(u.id)}
                      disabled={removeMutation.isPending}
                      className="p-1.5 text-gray-400 hover:text-red-500 rounded disabled:opacity-50"
                      title={`Remove ${u.name} from the team`}
                      aria-label={`Remove ${u.name} from the team`}
                    >
                      <UserMinus className="w-4 h-4" />
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table></div>
        )}
      </div>

      {showEdit && <TeamModal team={team} onClose={() => setShowEdit(false)} />}
      {showDelete && (
        <ConfirmModal
          title="Delete Team"
          message={`Are you sure you want to delete team "${team.name}"? Its members are kept and simply leave the team. This action cannot be undone.`}
          confirmLabel="Delete"
          danger
          onConfirm={() => { deleteMutation.mutate(); setShowDelete(false) }}
          onCancel={() => setShowDelete(false)}
        />
      )}
    </div>
  )
}
