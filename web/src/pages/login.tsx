import { useMutation } from '@connectrpc/connect-query'
import { useQueryClient } from '@tanstack/react-query'
import { type FormEvent, useState } from 'react'
import { useLocation, useNavigate } from 'react-router'
import { AuthService } from '../gen/canaryguard/v1/auth_pb.ts'
import { useTitle } from '../lib/hooks.ts'
import { Button, Problem, TextField } from '../parts/basics.tsx'
import { Bird } from '../parts/icon.tsx'

export function Login() {
  useTitle('Sign in')
  const login = useMutation(AuthService.method.login)
  const queries = useQueryClient()
  const navigate = useNavigate()
  const { state } = useLocation() as { state: { from?: string } | null }
  const [form, setForm] = useState({ login: '', password: '' })

  const submit = async (e: FormEvent) => {
    e.preventDefault()
    try {
      await login.mutateAsync(form)
    } catch {
      return // ошибка уже в login.error
    }
    queries.clear()
    void navigate(state?.from ?? '/', { replace: true })
  }

  return (
    <div className="app">
      <main className="gate">
        <form className="stack" onSubmit={(e) => void submit(e)}>
          <div className="brand">
            <Bird />
            CanaryGuard
          </div>
          <h1>Sign in</h1>
          {login.error && <Problem error={login.error} />}
          <TextField label="Login" autoComplete="username" required value={form.login} onChange={(e) => setForm({ ...form, login: e.target.value })} />
          <TextField label="Password" type="password" autoComplete="current-password" required value={form.password} onChange={(e) => setForm({ ...form, password: e.target.value })} />
          <Button kind="primary" type="submit" disabled={login.isPending}>
            Sign in
          </Button>
        </form>
      </main>
    </div>
  )
}
