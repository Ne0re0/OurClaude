import React, { Component, ReactNode } from 'react'
import { BrowserRouter, Routes, Route, Navigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { authApi, isUnauthorized } from './lib/api'
import Login from './components/Login'
import Layout from './components/Layout'
import Dashboard from './components/Dashboard'
import Users from './components/Users'
import Pools from './components/Pools'
import Accounts from './components/Accounts'
import Analytics from './components/Analytics'
import Logs from './components/Logs'
import Settings from './components/Settings'
import Admins from './components/Admins'
import Webhooks from './components/Webhooks'
import AuditLog from './components/AuditLog'
import Invites from './components/Invites'
import Downloads from './components/Downloads'
import ModelAliases from './components/ModelAliases'
import Sessions from './components/Sessions'
import InviteUse from './components/InviteUse'
import PoolDetail from './components/PoolDetail'
import AccountDetail from './components/AccountDetail'
import UserDetail from './components/UserDetail'
import SetupLink from './components/SetupLink'
import Teams from './components/Teams'
import TeamDetail from './components/TeamDetail'
import MCPServers from './components/MCPServers'
import Quotas from './components/Quotas'
import { ToastProvider } from './components/ToastProvider'

class ErrorBoundary extends Component<{children: ReactNode}, {error: Error | null}> {
  state = { error: null as Error | null }
  static getDerivedStateFromError(error: Error) { return { error } }
  render() {
    if (this.state.error) {
      return (
        <div className="flex items-center justify-center min-h-screen bg-gray-50 dark:bg-gray-900">
          <div className="text-center p-8">
            <h1 className="text-2xl font-bold text-gray-900 dark:text-white mb-2">Something went wrong</h1>
            <p className="text-gray-500 dark:text-gray-400 mb-4 text-sm">{this.state.error.message}</p>
            <button onClick={() => { this.setState({ error: null }); window.location.reload() }}
              className="px-4 py-2 bg-brand-500 text-white rounded-lg text-sm hover:bg-brand-600">
              Reload page
            </button>
          </div>
        </div>
      )
    }
    return this.props.children
  }
}

function App() {
  return (
    <ToastProvider>
      <BrowserRouter>
        <Routes>
          <Route path="/login" element={<LoginRoute />} />
          <Route path="/invite" element={<InviteUse />} />
          <Route path="/invite/:token" element={<InviteUse />} />
          <Route path="/setup/:token" element={<SetupLink />} />
<Route path="/*" element={<PrivateRoutes />} />
        </Routes>
      </BrowserRouter>
    </ToastProvider>
  )
}

function FullPageSpinner() {
  return (
    <div className="flex items-center justify-center min-h-screen">
      <div className="animate-spin rounded-full h-8 w-8 border-b-2 border-brand-500" />
    </div>
  )
}

// An admin who is already signed in has nothing to do on the login page.
function LoginRoute() {
  const { status, isFetching } = useQuery({
    queryKey: ['me'],
    queryFn: authApi.me,
    retry: false,
    // Re-check the session even when an admin is cached: it may have just been
    // revoked, and trusting the cache would bounce between /login and /quotas.
    refetchOnMount: 'always',
  })

  if (status === 'success' && !isFetching) {
    return <Navigate to="/quotas" replace />
  }
  if (status !== 'error' && isFetching) {
    return <FullPageSpinner />
  }
  return <Login />
}

function PrivateRoutes() {
  const { data, error, isLoading, refetch } = useQuery({
    queryKey: ['me'],
    queryFn: authApi.me,
    // Only a 401 means the session is gone. A 502/503 while the server or its
    // database restarts, or a network blip, is retried instead.
    retry: (failureCount, err) => !isUnauthorized(err) && failureCount < 6,
    retryDelay: attempt => Math.min(1000 * 2 ** attempt, 15_000),
    refetchInterval: 15 * 60 * 1000,
    refetchIntervalInBackground: true,
  })

  if (isLoading) {
    return <FullPageSpinner />
  }

  if (isUnauthorized(error)) {
    return <Navigate to="/login" replace />
  }

  if (!data) {
    return (
      <div className="flex flex-col items-center justify-center min-h-screen gap-3 text-sm text-gray-400">
        <p>Server unreachable{error instanceof Error ? ` (${error.message})` : ''}.</p>
        <button className="btn-primary" onClick={() => refetch()}>Retry</button>
      </div>
    )
  }

  return (
    <ErrorBoundary>
      <Layout admin={data}>
        <Routes>
          <Route path="/"          element={<Navigate to="/quotas" replace />} />
          <Route path="/dashboard" element={<Dashboard />} />
          <Route path="/users"     element={<Users />} />
          <Route path="/pools"     element={<Pools />} />
          <Route path="/pools/:id" element={<PoolDetail />} />
          <Route path="/accounts"  element={<Accounts />} />
          <Route path="/accounts/:id" element={<AccountDetail />} />
          <Route path="/users/:id" element={<UserDetail />} />
          <Route path="/analytics" element={<Analytics />} />
          <Route path="/logs"      element={<Logs />} />
          <Route path="/settings"  element={<Settings />} />
          <Route path="/admins"    element={<Admins />} />
          <Route path="/webhooks"  element={<Webhooks />} />
          <Route path="/audit"     element={<AuditLog />} />
          <Route path="/invites"   element={<Invites />} />
          <Route path="/downloads" element={<Downloads />} />
          <Route path="/aliases"  element={<ModelAliases />} />
          <Route path="/sessions" element={<Sessions />} />
          <Route path="/teams" element={<Teams />} />
          <Route path="/teams/:id" element={<TeamDetail />} />
          <Route path="/mcp-servers" element={<MCPServers />} />
          <Route path="/quotas" element={<Quotas />} />
        </Routes>
      </Layout>
    </ErrorBoundary>
  )
}

export default App
