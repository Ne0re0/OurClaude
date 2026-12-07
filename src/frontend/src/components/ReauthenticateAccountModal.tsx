import { useState } from 'react'
import { useMutation, useQueryClient } from '@tanstack/react-query'
import { CheckCircle, ExternalLink, Key, Loader2, X } from 'lucide-react'
import { Account, accountsApi } from '../lib/api'
import { OAuthService } from './services/oauth.js'
import { useToast } from './ToastProvider'

export default function ReauthenticateAccountModal({ account, onClose }: { account: Account; onClose: () => void }) {
  const [step, setStep] = useState<'idle' | 'authorizing' | 'exchanging'>('idle')
  const [oauthCode, setOauthCode] = useState('')
  const [authUrl, setAuthUrl] = useState('')
  const [error, setError] = useState('')
  const [oauthService] = useState(() => new OAuthService())
  const qc = useQueryClient()
  const toast = useToast()

  const mutation = useMutation({
    mutationFn: (credentialsJson: string) => accountsApi.reauthenticate(account.id, credentialsJson),
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ['accounts'] })
      qc.invalidateQueries({ queryKey: ['account-quota', account.id] })
      toast(`${account.name} re-authenticated`, true)
      onClose()
    },
  })

  async function startOAuth() {
    setError('')
    setOauthCode('')
    const url = await oauthService.getAuthUrl()
    setAuthUrl(url)
    setStep('authorizing')
    window.open(url, '_blank')
  }

  async function submitOAuthCode() {
    const trimmed = oauthCode.trim()
    if (!trimmed) return
    setStep('exchanging')
    setError('')
    try {
      const credentials = await oauthService.exchangeCode(trimmed)
      await mutation.mutateAsync(JSON.stringify(credentials))
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      setStep('authorizing')
    }
  }

  return (
    <div className="fixed inset-0 bg-black/50 flex items-center justify-center z-50 p-4">
      <div className="bg-white dark:bg-gray-800 rounded-2xl p-6 w-full max-w-lg shadow-2xl max-h-[90dvh] overflow-y-auto">
        <div className="flex items-center justify-between mb-2">
          <h2 className="text-lg font-semibold dark:text-white">Re-authenticate {account.name}</h2>
          <button onClick={onClose} className="text-gray-400 hover:text-gray-600 dark:hover:text-gray-200">
            <X className="w-5 h-5" />
          </button>
        </div>
        <p className="text-sm text-gray-500 dark:text-gray-400 mb-4">
          Sign in again to replace the expired OAuth credentials. The account, pools and usage history will be preserved.
        </p>
        <div className="mb-5 rounded-lg border border-amber-200 bg-amber-50 p-3 text-xs text-amber-800 dark:border-amber-800 dark:bg-amber-900/20 dark:text-amber-300">
          Use this dedicated login for OurClaude. Do not paste the same credentials file used by Claude Code: refresh tokens rotate, so sharing one can invalidate either session.
        </div>

        {step === 'idle' && (
          <button onClick={startOAuth} className="flex w-full items-center justify-center gap-2 rounded-lg bg-brand-500 px-4 py-2.5 text-sm font-medium text-white hover:bg-brand-600">
            <ExternalLink className="w-4 h-4" />
            Sign in via OAuth
          </button>
        )}

        {step === 'authorizing' && (
          <div className="space-y-3">
            <p className="text-sm text-gray-600 dark:text-gray-400">Authorize access in the opened window, then paste the full code here.</p>
            <a href={authUrl} target="_blank" rel="noopener noreferrer" className="inline-flex items-center gap-1.5 text-xs text-brand-500 hover:underline">
              <ExternalLink className="w-3 h-3" /> Reopen authorization window
            </a>
            <div className="flex gap-2">
              <input
                value={oauthCode}
                onChange={e => setOauthCode(e.target.value)}
                onKeyDown={e => e.key === 'Enter' && submitOAuthCode()}
                placeholder="code#state"
                autoFocus
                className="flex-1 rounded-lg border border-gray-200 bg-white px-3 py-2 text-sm text-gray-900 placeholder-gray-400 focus:outline-none focus:ring-2 focus:ring-brand-400 dark:border-gray-600 dark:bg-gray-900 dark:text-white"
              />
              <button onClick={submitOAuthCode} disabled={!oauthCode.trim()} className="flex items-center gap-2 rounded-lg bg-brand-500 px-4 py-2 text-sm font-medium text-white hover:bg-brand-600 disabled:opacity-50">
                <Key className="w-4 h-4" /> Submit
              </button>
            </div>
          </div>
        )}

        {step === 'exchanging' && (
          <div className="flex items-center gap-2 py-3 text-sm text-gray-500 dark:text-gray-400">
            <Loader2 className="w-4 h-4 animate-spin" /> Re-authenticating account…
          </div>
        )}

        {mutation.isSuccess && (
          <div className="flex items-center gap-2 py-3 text-sm text-green-600"><CheckCircle className="w-4 h-4" /> Account re-authenticated</div>
        )}
        {error && <p className="mt-4 text-sm text-red-600">{error}</p>}
      </div>
    </div>
  )
}
