import { useState } from "react";
import { useNavigate } from "react-router";
import { toast } from "sonner";
import { useStore } from "zustand";
import { logout } from "@/api/session";
import { sessionStore, type SessionStatus } from "@/api/session-store";
import type { ConsoleUser } from "@/api/types";
import { useI18n } from "@/app/i18n";

interface UseSessionResult {
  status: SessionStatus;
  user: ConsoleUser | null;
  isAuthenticated: boolean;
}

/** React binding for the in-memory session store. */
export function useSession(): UseSessionResult {
  const status = useStore(sessionStore, (state) => state.status);
  const user = useStore(sessionStore, (state) => state.user);
  return {
    status,
    user,
    isAuthenticated: status === "authenticated",
  };
}

export function useSignOut() {
  const { t } = useI18n();
  const navigate = useNavigate();
  const [signingOut, setSigningOut] = useState(false);

  const signOut = async () => {
    setSigningOut(true);
    try {
      await logout();
      toast.success(t("Signed out"));
    } catch {
      toast.warning(
        t("Your session may still be active. Reload the page and sign out again if needed."),
      );
    } finally {
      setSigningOut(false);
    }
    navigate("/login", { replace: true });
  };

  return { signOut, signingOut };
}
