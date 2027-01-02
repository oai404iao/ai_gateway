import { clearSession, getSession, sessionScope, setSession } from "@/api/session-store";
import type {
  ActivateInvitationInput,
  CompletePasswordResetInput,
  LoginInput,
  LoginResponse,
  RegisterInput,
} from "@/api/types";
import { readApiError } from "@/api/errors";
import { apiSend } from "@/api/client";
import { translate } from "@/app/i18n";

function applyLogin(data: LoginResponse): LoginResponse {
  setSession({
    status: "authenticated",
    accessToken: data.access_token,
    user: data.user,
  });
  return data;
}

async function startSession(
  path: string,
  input: LoginInput | RegisterInput | ActivateInvitationInput,
): Promise<LoginResponse> {
  // A rejected sign-in must not trigger a refresh of the previous session.
  const response = await fetch(path, {
    method: "POST",
    credentials: "include",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(input),
  });
  if (!response.ok) throw await readApiError(response);
  return applyLogin((await response.json()) as LoginResponse);
}

export function login(input: LoginInput) {
  return startSession("/console/v1/auth/login", input);
}

export function registerAccount(input: RegisterInput) {
  return startSession("/console/v1/auth/register", input);
}

export function activateInvitation(input: ActivateInvitationInput) {
  return startSession("/console/v1/auth/activate-invitation", input);
}

export async function completePasswordReset(
  input: CompletePasswordResetInput,
): Promise<LoginResponse> {
  const scope = sessionScope(getSession().user);
  const data = await apiSend<LoginResponse>("/auth/complete-password-reset", "POST", input);
  if (scope !== sessionScope(getSession().user))
    throw new Error(translate("Your session has changed."));
  return applyLogin(data);
}

export async function logout(): Promise<void> {
  const scope = sessionScope(getSession().user);
  try {
    await apiSend<void>("/auth/logout", "POST");
  } finally {
    if (scope === sessionScope(getSession().user)) clearSession();
  }
}
