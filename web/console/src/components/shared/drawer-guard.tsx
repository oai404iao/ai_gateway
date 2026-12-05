import { createContext, useContext, useEffect, useId, useLayoutEffect, useRef } from "react";

export interface DrawerGuardEntry {
  dirty: boolean;
  saving: boolean;
  onBypass?: () => void;
}

export interface DrawerGuardContextValue {
  register: (id: string, entry: DrawerGuardEntry) => void;
  unregister: (id: string) => void;
  runGuarded: (action: () => void) => void;
}

export const DrawerGuardContext = createContext<DrawerGuardContextValue | null>(null);

export function useDrawerGuard() {
  return useContext(DrawerGuardContext);
}

/**
 * Registers a form's dirty/saving state with an enclosing ContextDrawer (if any),
 * so Escape, backdrop clicks, Close button, tab switches, and prev/next navigation are guarded.
 */
export function useRegisterDrawerDraft(dirty: boolean, saving: boolean, onBypass?: () => void) {
  const ctx = useContext(DrawerGuardContext);
  const id = useId();
  const onBypassRef = useRef(onBypass);

  useLayoutEffect(() => {
    onBypassRef.current = onBypass;
  });

  useEffect(() => {
    if (!ctx) return;
    ctx.register(id, {
      dirty,
      saving,
      onBypass: () => onBypassRef.current?.(),
    });
    return () => {
      ctx.unregister(id);
    };
  }, [ctx, id, dirty, saving]);
}
