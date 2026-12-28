import { useEffect, useState } from 'react';
import { setBackendReachabilityListener } from '../api/client';
import { getCurrentNetworkState, subscribeNetworkChanges } from '../platform/network';

export function useNetwork() {
  const [online, setOnline] = useState<boolean>(
    typeof navigator !== 'undefined' ? navigator.onLine : true,
  );
  const [connectionType, setConnectionType] = useState<string>('unknown');
  const [backendReachable, setBackendReachable] = useState<boolean>(true);

  useEffect(() => {
    let active = true;
    void getCurrentNetworkState().then((state) => {
      if (active) {
        setOnline(state.connected);
        setConnectionType(state.connectionType);
      }
    });
    const unsubscribe = subscribeNetworkChanges((state) => {
      setOnline(state.connected);
      setConnectionType(state.connectionType);
      if (state.connected) {
        setBackendReachable(true);
      }
    });
    setBackendReachabilityListener((reachable) => {
      setBackendReachable(reachable);
    });
    return () => {
      active = false;
      unsubscribe();
      setBackendReachabilityListener(null);
    };
  }, []);

  return { online, connectionType, backendReachable };
}
