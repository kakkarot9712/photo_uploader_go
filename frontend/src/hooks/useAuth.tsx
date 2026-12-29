import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useState,
  type ReactNode,
} from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { api } from '../api/endpoints';
import {
  ApiError,
  setCsrfToken,
  setUnauthorizedHandler,
} from '../api/client';
import {
  clearSessionToken,
  saveSessionToken,
} from '../platform/auth-storage';
import { subscribeAppResume } from '../platform/lifecycle';
import type { SessionResponse } from '../types/api';

interface AuthContextValue {
  session: SessionResponse | null;
  loading: boolean;
  sessionExpired: boolean;
  backendUnreachable: boolean;
  login: (username: string, password: string) => Promise<void>;
  logout: () => Promise<void>;
  refreshSession: () => Promise<void>;
  clearExpiredNotice: () => void;
}

const AuthContext = createContext<AuthContextValue | null>(null);

export function AuthProvider({ children }: { children: ReactNode }) {
  const queryClient = useQueryClient();
  const [session, setSession] = useState<SessionResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [sessionExpired, setSessionExpired] = useState(false);
  const [backendUnreachable, setBackendUnreachable] = useState(false);

  const clearAuthState = useCallback(
    async (expired: boolean) => {
      setCsrfToken(null);
      await clearSessionToken();
      setSession(null);
      setSessionExpired(expired);
      queryClient.clear();
    },
    [queryClient],
  );

  const refreshSession = useCallback(async () => {
    try {
      const data = await api.session();
      setCsrfToken(data.csrfToken);
      setSession(data);
      setSessionExpired(false);
      setBackendUnreachable(false);
    } catch (err) {
      if (err instanceof ApiError && err.isNetworkError) {
        setBackendUnreachable(true);
      } else {
        setCsrfToken(null);
        await clearSessionToken();
        setSession(null);
        setBackendUnreachable(false);
      }
    } finally {
      setLoading(false);
    }
  }, []);

  useEffect(() => {
    setUnauthorizedHandler(() => {
      void clearAuthState(true);
    });
    return () => setUnauthorizedHandler(null);
  }, [clearAuthState]);

  useEffect(() => {
    void refreshSession();
  }, [refreshSession]);

  // Re-validate session when app/tab resumes to detect expiry promptly.
  useEffect(() => {
    return subscribeAppResume(() => {
      if (session) {
        void refreshSession();
      }
    });
  }, [session, refreshSession]);

  const login = useCallback(async (username: string, password: string) => {
    const data = await api.login({ username, password });
    if (!data.sessionToken) {
      throw new ApiError('Login response did not include a session token.', 500, 'invalid_response');
    }
    setCsrfToken(data.csrfToken);
    await saveSessionToken(data.sessionToken);
    setSession({
      authenticated: data.authenticated,
      username: data.username,
      csrfToken: data.csrfToken,
      expiresAt: data.expiresAt,
    });
    setSessionExpired(false);
    setBackendUnreachable(false);
  }, []);

  const logout = useCallback(async () => {
    try {
      await api.logout();
    } catch {
      // Clear local session even if backend is temporarily unreachable.
    } finally {
      await clearAuthState(false);
    }
  }, [clearAuthState]);

  const clearExpiredNotice = useCallback(() => setSessionExpired(false), []);

  const value = useMemo<AuthContextValue>(
    () => ({
      session,
      loading,
      sessionExpired,
      backendUnreachable,
      login,
      logout,
      refreshSession,
      clearExpiredNotice,
    }),
    [session, loading, sessionExpired, backendUnreachable, login, logout, refreshSession, clearExpiredNotice],
  );

  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>;
}

export function useAuth(): AuthContextValue {
  const ctx = useContext(AuthContext);
  if (!ctx) {
    throw new Error('useAuth must be used inside AuthProvider');
  }
  return ctx;
}
