import { useState, type FormEvent } from 'react';
import { useLocation, useNavigate } from 'react-router-dom';
import { Eye, EyeOff, Lock, Server } from 'lucide-react';
import { ApiError, resolveApiBaseUrl } from '../api/client';
import { Button } from '../components/Button';
import { Card } from '../components/Card';
import { ErrorBanner } from '../components/ErrorBanner';
import { useAuth } from '../hooks/useAuth';
import { useSettings } from '../hooks/useSettings';
import { isNativePlatform } from '../platform';

export function LoginPage() {
  const { login, sessionExpired, backendUnreachable, clearExpiredNotice } = useAuth();
  const { serverBaseUrl, setServerBaseUrl } = useSettings();
  const navigate = useNavigate();
  const location = useLocation();
  const from = (location.state as { from?: string } | null)?.from ?? '/';

  const [username, setUsername] = useState('admin');
  const [password, setPassword] = useState('');
  const [showPassword, setShowPassword] = useState(false);
  const [showServerConfig, setShowServerConfig] = useState(
    isNativePlatform() && !resolveApiBaseUrl(),
  );
  const [serverDraft, setServerDraft] = useState(serverBaseUrl || resolveApiBaseUrl());
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const activeEndpoint = resolveApiBaseUrl() || 'Same-origin server';

  const handleSubmit = async (e: FormEvent) => {
    e.preventDefault();
    setError(null);
    clearExpiredNotice();

    if (showServerConfig && serverDraft.trim()) {
      setServerBaseUrl(serverDraft.trim());
    }

    if (!username.trim() || !password) {
      setError('Enter both your username and password.');
      return;
    }

    setSubmitting(true);
    try {
      await login(username.trim(), password);
      navigate(from, { replace: true });
    } catch (err) {
      if (err instanceof ApiError) {
        if (err.status === 429) {
          setError('Too many failed attempts. Please wait a few minutes and try again.');
        } else {
          setError(err.message);
        }
      } else {
        setError('Unable to sign in. Please try again.');
      }
    } finally {
      setSubmitting(false);
    }
  };

  return (
    <div className="flex min-h-screen items-center justify-center bg-slate-50 pt-[calc(2.5rem+var(--safe-top))] pr-[calc(1rem+var(--safe-right))] pb-[calc(2.5rem+var(--safe-bottom))] pl-[calc(1rem+var(--safe-left))] dark:bg-slate-950">
      <div className="w-full max-w-sm">
        <div className="mb-6 flex flex-col items-center text-center">
          <img src="/favicon.svg" alt="" className="mb-3 h-12 w-12 rounded-xl shadow-xs" />
          <h1 className="text-2xl font-bold tracking-tight text-slate-900 dark:text-slate-100">
            Photo Vault
          </h1>
          <p className="mt-1 text-sm text-slate-500 dark:text-slate-400">
            Private direct-to-R2 photo uploader
          </p>
        </div>

        <Card className="p-6">
          <form onSubmit={(e) => void handleSubmit(e)} className="space-y-4">
            {sessionExpired && !error && (
              <ErrorBanner
                title="Session expired"
                message="Please sign in again to continue."
              />
            )}
            {backendUnreachable && !error && (
              <ErrorBanner
                title="Backend unreachable"
                message="Check that your Raspberry Pi is running and Tailscale is connected."
              />
            )}
            {error && <ErrorBanner message={error} />}

            <div>
              <label
                htmlFor="username"
                className="mb-1.5 block text-sm font-medium text-slate-700 dark:text-slate-200"
              >
                Username
              </label>
              <input
                id="username"
                type="text"
                autoComplete="username"
                autoCapitalize="none"
                value={username}
                onChange={(e) => setUsername(e.target.value)}
                required
                className="block w-full rounded-lg border border-slate-300 bg-white px-3 py-2.5 text-sm text-slate-900 placeholder:text-slate-400 focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20 focus:outline-none dark:border-slate-700 dark:bg-slate-950 dark:text-slate-100"
              />
            </div>

            <div>
              <label
                htmlFor="password"
                className="mb-1.5 block text-sm font-medium text-slate-700 dark:text-slate-200"
              >
                Password
              </label>
              <div className="relative">
                <input
                  id="password"
                  type={showPassword ? 'text' : 'password'}
                  autoComplete="current-password"
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  required
                  className="block w-full rounded-lg border border-slate-300 bg-white py-2.5 pr-10 pl-3 text-sm text-slate-900 placeholder:text-slate-400 focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20 focus:outline-none dark:border-slate-700 dark:bg-slate-950 dark:text-slate-100"
                />
                <button
                  type="button"
                  onClick={() => setShowPassword((v) => !v)}
                  aria-label={showPassword ? 'Hide password' : 'Show password'}
                  className="absolute inset-y-0 right-0 flex items-center px-3 text-slate-500 hover:text-slate-700 dark:hover:text-slate-300"
                >
                  {showPassword ? <EyeOff className="h-4 w-4" /> : <Eye className="h-4 w-4" />}
                </button>
              </div>
            </div>

            {showServerConfig && (
              <div className="rounded-lg border border-slate-200 bg-slate-50 p-3 dark:border-slate-800 dark:bg-slate-950/60">
                <label
                  htmlFor="server-url"
                  className="mb-1.5 flex items-center gap-1.5 text-xs font-medium text-slate-700 dark:text-slate-300"
                >
                  <Server className="h-3.5 w-3.5" aria-hidden="true" />
                  Backend URL (HTTP or HTTPS)
                </label>
                <input
                  id="server-url"
                  type="text"
                  inputMode="url"
                  autoCapitalize="none"
                  autoCorrect="off"
                  placeholder="http://192.168.1.10:8080 or https://pi.tailnet.ts.net"
                  value={serverDraft}
                  onChange={(e) => setServerDraft(e.target.value)}
                  className="block w-full rounded-lg border border-slate-300 bg-white px-3 py-2 text-xs text-slate-900 placeholder:text-slate-400 focus:border-sky-500 focus:ring-2 focus:ring-sky-500/20 focus:outline-none dark:border-slate-700 dark:bg-slate-900 dark:text-slate-100"
                />
                <p className="mt-1.5 text-[11px] text-slate-500 dark:text-slate-400">
                  Leave empty for same-origin mode. Missing scheme defaults to http://.
                </p>
              </div>
            )}

            <Button type="submit" size="lg" className="w-full" disabled={submitting}>
              <Lock className="h-4 w-4" aria-hidden="true" />
              {submitting ? 'Signing in…' : 'Sign in'}
            </Button>
          </form>

          <div className="mt-4 flex items-center justify-between border-t border-slate-100 pt-3 text-xs text-slate-500 dark:border-slate-800 dark:text-slate-400">
            <span className="truncate">Server: {activeEndpoint}</span>
            <button
              type="button"
              onClick={() => setShowServerConfig((v) => !v)}
              className="ml-2 shrink-0 font-medium text-sky-600 hover:underline dark:text-sky-400"
            >
              {showServerConfig ? 'Hide' : 'Configure'}
            </button>
          </div>
        </Card>
      </div>
    </div>
  );
}
