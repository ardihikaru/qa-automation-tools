// The AI switch of the Configuration page, shared by every control that needs a model. The server
// enforces it; this only keeps those controls disabled. Unknown (loading, error) counts as off.
import { createContext, ReactNode, useCallback, useContext, useEffect, useState } from 'react';
import { useAuth } from '../auth/AuthContext';

export const AI_OFF_HINT = 'AI is turned off in Configuration';

const AiContext = createContext<{ enabled: boolean; setEnabled: (on: boolean) => Promise<void> }>({
  enabled: false,
  setEnabled: async () => undefined,
});

export function AiStatusProvider({ children }: { children: ReactNode }) {
  const { user } = useAuth();
  const signedIn = !!user;
  const [enabled, set] = useState(false);

  const load = useCallback(async () => {
    try {
      const res = await fetch('/api/settings/ai', { credentials: 'include' });
      set(res.ok && (await res.json()).enabled === true);
    } catch {
      set(false);
    }
  }, []);

  useEffect(() => {
    if (!signedIn) return;
    void load();
    window.addEventListener('focus', load);
    return () => window.removeEventListener('focus', load);
  }, [signedIn, load]);

  const setEnabled = useCallback(async (on: boolean) => {
    const res = await fetch('/api/settings/ai', {
      method: 'PUT',
      credentials: 'include',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ enabled: on }),
    });
    if (!res.ok) {
      const b = await res.json().catch(() => ({}));
      throw new Error(b?.error || `Could not change the AI setting (${res.status})`);
    }
    set(on);
  }, []);

  return <AiContext.Provider value={{ enabled, setEnabled }}>{children}</AiContext.Provider>;
}

export const useAi = () => useContext(AiContext);
export const useAiEnabled = () => useContext(AiContext).enabled;
