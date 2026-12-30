import type { CredentialTransport, OAuthCredentialView, OAuthStartInput } from "@/api/types";
import { ApiError } from "@/api/errors";
import { translate } from "@/app/i18n";

export const NO_PROXY = "__none__";
export const MAX_BATCH_SIZE = 100;

export function errorMessage(error: unknown, provider: string): string {
  if (error instanceof ApiError) {
    if (error.isConflict) {
      return translate("This OAuth credential is already connected or changed elsewhere.");
    }
    switch (
      error.code?.startsWith(`${provider}_`) ? error.code.slice(provider.length + 1) : error.code
    ) {
      case "oauth_state_mismatch":
        return translate("The OAuth callback state did not match. Start a new authorization.");
      case "oauth_flow_expired":
        return translate("The OAuth flow expired. Start a new authorization.");
      case "refresh_token_invalid":
        return translate("The refresh token is no longer valid. Connect the account again.");
      case "account_changed":
        return translate("The refreshed token belongs to a different workspace or member.");
      case "network_policy_invalid":
        return translate("The selected outbound proxy is unavailable.");
    }
  }
  return error instanceof Error ? error.message : "Request failed";
}

export interface CredentialSettingsState {
  label: string;
  transport_kind: CredentialTransport;
  proxy_id: string;
  quota_threshold_percent: string;
}

export interface ImportState extends CredentialSettingsState {
  id_token: string;
  access_token: string;
  refresh_token: string;
  account_id: string;
  user_id: string;
}

export interface EditState extends CredentialSettingsState {
  enabled: boolean;
  session_identity_mapping_enabled: boolean;
}

export const EMPTY_SETTINGS: CredentialSettingsState = {
  label: "",
  transport_kind: null,
  proxy_id: "",
  quota_threshold_percent: "95",
};

export const EMPTY_IMPORT: ImportState = {
  ...EMPTY_SETTINGS,
  id_token: "",
  access_token: "",
  refresh_token: "",
  account_id: "",
  user_id: "",
};

export function parsePositiveInteger(value: string): number | null {
  const parsed = Number(value);
  return Number.isInteger(parsed) && parsed > 0 ? parsed : null;
}

export function parseSettings(state: CredentialSettingsState): Required<OAuthStartInput> | null {
  const threshold = parsePositiveInteger(state.quota_threshold_percent);
  if (!state.label.trim() || threshold === null || threshold > 100) {
    return null;
  }
  return {
    label: state.label.trim(),
    transport_kind: state.transport_kind,
    proxy_id: state.proxy_id || null,
    quota_threshold_percent: threshold,
  };
}

export function downloadJson(value: unknown, filename: string) {
  const url = URL.createObjectURL(
    new Blob([JSON.stringify(value, null, 2)], {
      type: "application/json",
    }),
  );
  const anchor = document.createElement("a");
  anchor.href = url;
  anchor.download = filename;
  anchor.click();
  URL.revokeObjectURL(url);
}

export const authLabels: Record<OAuthCredentialView["auth_status"], string> = {
  valid: "Authentication valid",
  expired: "Token expired",
  uncertain: "Token refresh uncertain",
  reauth_required: "Reauthorization required",
};
