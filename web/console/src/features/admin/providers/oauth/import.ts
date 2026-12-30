import type { CredentialTransport, ProxyView } from "@/api/types";
import { ApiError } from "@/api/errors";
import { translate } from "@/app/i18n";

export type OAuthImportSource = "ai_gateway" | "cpa" | "sub2api" | "generic";

export interface OAuthImportDocument {
  name: string;
  content: string;
}

export interface ImportedProxyDraft {
  id: string;
  source: OAuthImportSource;
  source_name: string;
  source_key: string;
  name: string;
  proxy_url: string;
  username: string | null;
  password: string | null;
  no_proxy_hosts: string[];
  enabled: boolean;
  existing_proxy_id: string;
  errors: string[];
}

export type OAuthImportStatus = "pending" | "importing" | "imported" | "failed";

export interface OAuthCredentialImportDraft {
  provider_kind: string;
  provider_data?: Record<string, unknown>;
  id: string;
  source: OAuthImportSource;
  source_name: string;
  selected: boolean;
  label: string;
  email: string;
  account_id: string;
  user_id: string;
  id_token: string;
  access_token: string;
  refresh_token: string;
  source_proxy_key: string;
  transport_kind?: CredentialTransport;
  proxy_id: string;
  quota_threshold_percent: string;
  enabled: boolean;
  session_identity_mapping_enabled?: boolean;
  warnings: string[];
  errors: string[];
  status: OAuthImportStatus;
  result_message: string;
}

export interface OAuthImportParseResult {
  credentials: OAuthCredentialImportDraft[];
  proxies: ImportedProxyDraft[];
  errors: string[];
}

const MAX_CREDENTIALS = 500;
const MAX_PROXIES = 500;
const PROXY_PROTOCOLS = new Set(["http:", "https:", "socks4:", "socks4a:", "socks5:", "socks5h:"]);

type JsonRecord = Record<string, unknown>;

interface ParseAccumulator {
  credentials: OAuthCredentialImportDraft[];
  proxies: ImportedProxyDraft[];
  errors: string[];
}

interface ParsedProxyUrl {
  proxyUrl: string;
  username: string | null;
  password: string | null;
  error: string | null;
}

export function parseOAuthImportDocuments(
  documents: OAuthImportDocument[],
  defaultProvider = "",
): OAuthImportParseResult {
  const result: ParseAccumulator = {
    credentials: [],
    proxies: [],
    errors: [],
  };

  documents.forEach((document, documentIndex) => {
    const trimmed = document.content.trim();
    if (!trimmed) {
      result.errors.push(`${document.name}: Import document is empty.`);
      return;
    }
    let value: unknown;
    try {
      value = JSON.parse(trimmed) as unknown;
    } catch {
      result.errors.push(`${document.name}: JSON parsing failed.`);
      return;
    }
    parseValue(value, document.name, `document-${documentIndex + 1}`, result);
  });

  if (result.credentials.length > MAX_CREDENTIALS) {
    result.errors.push(`Import supports at most ${MAX_CREDENTIALS} credentials at a time.`);
    result.credentials = result.credentials.slice(0, MAX_CREDENTIALS);
  }
  if (result.proxies.length > MAX_PROXIES) {
    result.errors.push(`Import supports at most ${MAX_PROXIES} proxies at a time.`);
    result.proxies = result.proxies.slice(0, MAX_PROXIES);
  }
  for (const row of result.credentials) row.provider_kind ||= defaultProvider;
  markDuplicateCredentials(result.credentials);
  return result;
}

function parseValue(
  value: unknown,
  sourceName: string,
  documentKey: string,
  result: ParseAccumulator,
): void {
  if (Array.isArray(value)) {
    value.forEach((item, index) =>
      parseValue(item, sourceName, `${documentKey}-item-${index + 1}`, result),
    );
    return;
  }
  if (!isRecord(value)) {
    result.errors.push(`${sourceName}: Unsupported JSON root.`);
    return;
  }

  const payload = isRecord(value.data) ? value.data : value;
  if (
    payload.type === "ai-gateway-codex-credentials" ||
    payload.type === "ai-gateway-oauth-credentials"
  ) {
    parseNativeBundle(payload, sourceName, documentKey, result);
    return;
  }
  if (Array.isArray(payload.accounts)) {
    parseSub2ApiBundle(payload, sourceName, documentKey, result);
    return;
  }
  parsePortableCredential(payload, sourceName, documentKey, "cpa", result);
}

function parseNativeBundle(
  payload: JsonRecord,
  sourceName: string,
  documentKey: string,
  result: ParseAccumulator,
): void {
  if (payload.version !== (payload.type === "ai-gateway-oauth-credentials" ? 4 : 3)) {
    result.errors.push(
      translate("{name}: Use a version 3 or 4 ai-gateway export.", { name: sourceName }),
    );
    return;
  }
  if (!Array.isArray(payload.credentials)) {
    result.errors.push(`${sourceName}: Native bundle has no credentials array.`);
    return;
  }
  const proxyKeyMap = parseProxyArray(
    payload.proxies,
    sourceName,
    documentKey,
    "ai_gateway",
    result,
  );
  payload.credentials.forEach((value, index) => {
    if (!isRecord(value)) {
      result.errors.push(`${sourceName}: Credential ${index + 1} is not an object.`);
      return;
    }
    if (payload.version === 4 && !stringValue(value.provider_kind)) {
      result.errors.push(`${sourceName}: Credential ${index + 1} has no provider_kind.`);
      return;
    }
    const rawProxyKey = stringValue(value.proxy_key);
    const sourceProxyKey = rawProxyKey ? (proxyKeyMap.get(rawProxyKey) ?? "") : "";
    const draft = normalizeCredential({
      value,
      source: "ai_gateway",
      sourceName,
      itemKey: `${documentKey}-credential-${index + 1}`,
      sourceProxyKey,
      defaultLabel: `OAuth credential ${index + 1}`,
    });
    if (payload.version === 4) {
      const transport = value.transport_kind;
      if (transport != null && transport !== "go" && transport !== "rust") {
        result.errors.push(
          translate("{name}: Credential {number} has an invalid transport.", {
            name: sourceName,
            number: index + 1,
          }),
        );
        return;
      }
      draft.transport_kind = transport;
      if (typeof value.session_identity_mapping_enabled === "boolean") {
        draft.session_identity_mapping_enabled = value.session_identity_mapping_enabled;
      }
    }
    result.credentials.push(draft);
  });
}

function parseSub2ApiBundle(
  payload: JsonRecord,
  sourceName: string,
  documentKey: string,
  result: ParseAccumulator,
): void {
  const proxyKeyMap = parseProxyArray(payload.proxies, sourceName, documentKey, "sub2api", result);
  const accounts = Array.isArray(payload.accounts) ? payload.accounts : [];
  let accepted = 0;
  accounts.forEach((value, index) => {
    if (!isRecord(value)) return;
    const platform = stringValue(value.platform).toLowerCase();
    const accountType = stringValue(value.type).toLowerCase();
    if ((platform && platform !== "openai") || (accountType && accountType !== "oauth")) {
      return;
    }
    const credentials = isRecord(value.credentials) ? value.credentials : value;
    if (!hasCredentialMaterial(credentials)) return;
    accepted += 1;
    const rawProxyKey = stringValue(value.proxy_key);
    const sourceProxyKey = rawProxyKey ? (proxyKeyMap.get(rawProxyKey) ?? "") : "";
    result.credentials.push(
      normalizeCredential({
        value: {
          ...credentials,
          name: stringValue(value.name),
        },
        source: "sub2api",
        sourceName,
        itemKey: `${documentKey}-account-${index + 1}`,
        sourceProxyKey,
        defaultLabel: `Sub2API Subscription account ${accepted}`,
      }),
    );
  });
  if (accepted === 0) {
    result.errors.push(`${sourceName}: No OpenAI OAuth credentials were found.`);
  }
}

function parsePortableCredential(
  value: JsonRecord,
  sourceName: string,
  documentKey: string,
  preferredSource: OAuthImportSource,
  result: ParseAccumulator,
): void {
  const source = preferredSource;
  if (!hasCredentialMaterial(value)) {
    result.errors.push(`${sourceName}: No OAuth token fields were found.`);
    return;
  }
  let sourceProxyKey = "";
  const rawProxyUrl = firstString(value, [["proxy_url"], ["proxyUrl"]]);
  if (rawProxyUrl) {
    const proxy = normalizeProxy({
      value: {
        name: `${firstString(value, [["email"], ["name"]]) || "OAuth"} proxy`,
        proxy_url: rawProxyUrl,
      },
      source,
      sourceName,
      sourceKey: `${documentKey}-inline-proxy`,
      fallbackName: `${sourceName} proxy`,
    });
    sourceProxyKey = proxy.source_key;
    result.proxies.push(proxy);
  }
  result.credentials.push(
    normalizeCredential({
      value,
      source,
      sourceName,
      itemKey: `${documentKey}-credential`,
      sourceProxyKey,
      defaultLabel: fileStem(sourceName) || "OAuth credential",
    }),
  );
}

function parseProxyArray(
  value: unknown,
  sourceName: string,
  documentKey: string,
  source: OAuthImportSource,
  result: ParseAccumulator,
): Map<string, string> {
  const keyMap = new Map<string, string>();
  if (!Array.isArray(value)) return keyMap;
  value.forEach((proxyValue, index) => {
    if (!isRecord(proxyValue)) {
      result.errors.push(`${sourceName}: Proxy ${index + 1} is not an object.`);
      return;
    }
    const rawKey =
      firstString(proxyValue, [["proxy_key"], ["proxyKey"], ["id"]]) || `proxy-${index + 1}`;
    const sourceKey = `${documentKey}-proxy-${rawKey}`;
    const proxy = normalizeProxy({
      value: proxyValue,
      source,
      sourceName,
      sourceKey,
      fallbackName: `Imported proxy ${index + 1}`,
    });
    keyMap.set(rawKey, sourceKey);
    result.proxies.push(proxy);
  });
  return keyMap;
}

function normalizeProxy({
  value,
  source,
  sourceName,
  sourceKey,
  fallbackName,
}: {
  value: JsonRecord;
  source: OAuthImportSource;
  sourceName: string;
  sourceKey: string;
  fallbackName: string;
}): ImportedProxyDraft {
  const protocol = firstString(value, [["protocol"]]);
  const host = firstString(value, [["host"]]);
  const port = numberValue(value.port);
  const assembledUrl =
    protocol && host && port !== null ? `${protocol}://${formatHost(host)}:${port}` : "";
  const parsed = parseProxyUrl(firstString(value, [["proxy_url"], ["proxyUrl"]]) || assembledUrl);
  const username = firstString(value, [["username"]]) || parsed.username;
  const password = firstString(value, [["password"]]) || parsed.password;
  const errors = parsed.error ? [parsed.error] : [];
  const status = stringValue(value.status).toLowerCase();
  return {
    id: sourceKey,
    source,
    source_name: sourceName,
    source_key: sourceKey,
    name: firstString(value, [["name"]]) || fallbackName,
    proxy_url: parsed.proxyUrl,
    username: username || null,
    password: password || null,
    no_proxy_hosts: stringArray(value.no_proxy_hosts),
    enabled: booleanValue(value.enabled, status !== "inactive" && status !== "disabled"),
    existing_proxy_id: "",
    errors,
  };
}

function normalizeCredential({
  value,
  source,
  sourceName,
  itemKey,
  sourceProxyKey,
  defaultLabel,
}: {
  value: JsonRecord;
  source: OAuthImportSource;
  sourceName: string;
  itemKey: string;
  sourceProxyKey: string;
  defaultLabel: string;
}): OAuthCredentialImportDraft {
  const accessToken = firstString(value, [
    ["tokens", "access_token"],
    ["tokens", "accessToken"],
    ["access_token"],
    ["accessToken"],
    ["token"],
  ]);
  const refreshToken = firstString(value, [
    ["tokens", "refresh_token"],
    ["tokens", "refreshToken"],
    ["refresh_token"],
    ["refreshToken"],
  ]);
  const idToken = firstString(value, [
    ["tokens", "id_token"],
    ["tokens", "idToken"],
    ["id_token"],
    ["idToken"],
  ]);
  const claims = decodeJwtClaims(idToken || accessToken);
  const native = source === "ai_gateway";
  const email =
    native && "email" in value
      ? stringValue(value.email)
      : firstString(value, [["email"], ["user", "email"]]) || claimEmail(claims);
  const accountId =
    native && "account_id" in value
      ? stringValue(value.account_id)
      : firstString(value, [
          ["tokens", "account_id"],
          ["tokens", "accountId"],
          ["tokens", "chatgpt_account_id"],
          ["tokens", "chatgptAccountId"],
          ["chatgpt_account_id"],
          ["chatgptAccountId"],
          ["account_id"],
          ["accountId"],
          ["account", "id"],
          ["account", "account_id"],
          ["account", "chatgpt_account_id"],
        ]) || claimAccountId(claims);
  const userId =
    native && "user_id" in value
      ? stringValue(value.user_id)
      : firstString(value, [
          ["chatgpt_user_id"],
          ["chatgptUserId"],
          ["user_id"],
          ["userId"],
          ["user", "id"],
          ["account", "user_id"],
          ["account", "chatgpt_user_id"],
        ]) || claimUserId(claims);
  const label =
    firstString(value, [["label"], ["name"], ["user", "name"]]) ||
    email ||
    accountId ||
    defaultLabel;
  const warnings: string[] = [];
  const errors: string[] = [];
  if (!idToken) warnings.push("ID token is missing; identity will be read from the access token.");
  if (!accountId) {
    warnings.push("No workspace account ID was found; personal credentials can omit it.");
  }
  if (!label.trim()) errors.push("Label is required.");
  if (!accessToken) errors.push("Access token is required.");
  if (!refreshToken) errors.push("Refresh token is required.");
  const threshold = boundedPercentString(value.quota_threshold_percent, "95");
  if (threshold === null) errors.push("Quota threshold must be from 1 to 100.");
  return {
    id: itemKey,
    source,
    source_name: sourceName,
    selected: errors.length === 0,
    provider_kind: stringValue(value.provider_kind),
    provider_data: isRecord(value.provider_data) ? value.provider_data : undefined,
    label: label.slice(0, 100),
    email,
    account_id: accountId,
    user_id: userId,
    id_token: idToken,
    access_token: accessToken,
    refresh_token: refreshToken,
    source_proxy_key: sourceProxyKey,
    proxy_id: "",
    quota_threshold_percent: threshold ?? stringValue(value.quota_threshold_percent),
    enabled: booleanValue(value.enabled, true),
    warnings,
    errors,
    status: "pending",
    result_message: "",
  };
}

function parseProxyUrl(value: string): ParsedProxyUrl {
  if (!value) {
    return {
      proxyUrl: "",
      username: null,
      password: null,
      error: "Proxy URL is required.",
    };
  }
  try {
    const url = new URL(value);
    if (
      !PROXY_PROTOCOLS.has(url.protocol) ||
      !url.hostname ||
      (url.pathname !== "" && url.pathname !== "/") ||
      url.search ||
      url.hash
    ) {
      throw new Error("unsupported proxy URL");
    }
    const username = url.username ? decodeURIComponent(url.username) : null;
    const password = url.password ? decodeURIComponent(url.password) : null;
    url.username = "";
    url.password = "";
    return {
      proxyUrl: `${url.protocol}//${url.host}`,
      username,
      password,
      error: null,
    };
  } catch {
    return {
      proxyUrl: value,
      username: null,
      password: null,
      error: "Enter a valid HTTP(S) or SOCKS proxy URL.",
    };
  }
}

function markDuplicateCredentials(credentials: OAuthCredentialImportDraft[]): void {
  const seen = new Map<string, number>();
  credentials.forEach((credential, index) => {
    const key =
      credential.account_id && credential.user_id
        ? JSON.stringify(["member", credential.account_id, credential.user_id])
        : credential.account_id && credential.email
          ? JSON.stringify(["email", credential.account_id, credential.email.toLowerCase()])
          : credential.user_id
            ? JSON.stringify(["personal", credential.user_id])
            : credential.refresh_token
              ? `refresh:${credential.refresh_token}`
              : credential.access_token
                ? `access:${credential.access_token}`
                : "";
    if (!key) return;
    const identity = JSON.stringify([credential.provider_kind, key]);
    const prior = seen.get(identity);
    if (prior === undefined) {
      seen.set(identity, index);
      return;
    }
    credential.errors = [...credential.errors, `Duplicate of import row ${prior + 1}.`];
    credential.selected = false;
  });
}

function hasCredentialMaterial(value: JsonRecord): boolean {
  return Boolean(
    firstString(value, [
      ["tokens", "access_token"],
      ["tokens", "accessToken"],
      ["access_token"],
      ["accessToken"],
      ["token"],
      ["refresh_token"],
      ["refreshToken"],
      ["id_token"],
      ["idToken"],
    ]),
  );
}

function firstString(value: JsonRecord, paths: string[][]): string {
  for (const path of paths) {
    let current: unknown = value;
    for (const segment of path) {
      if (!isRecord(current)) {
        current = undefined;
        break;
      }
      current = current[segment];
    }
    const candidate = stringValue(current);
    if (candidate) return candidate;
  }
  return "";
}

function decodeJwtClaims(token: string): JsonRecord | null {
  if (!token) return null;
  const parts = token.split(".");
  if (parts.length !== 3 || !parts[1]) return null;
  try {
    const normalized = parts[1].replace(/-/g, "+").replace(/_/g, "/");
    const padded = normalized.padEnd(Math.ceil(normalized.length / 4) * 4, "=");
    const binary = atob(padded);
    const bytes = Uint8Array.from(binary, (character) => character.charCodeAt(0));
    const decoded = JSON.parse(new TextDecoder().decode(bytes)) as unknown;
    return isRecord(decoded) ? decoded : null;
  } catch {
    return null;
  }
}

function claimEmail(claims: JsonRecord | null): string {
  if (!claims) return "";
  return firstString(claims, [["email"], ["https://api.openai.com/profile", "email"]]);
}

function claimAccountId(claims: JsonRecord | null): string {
  if (!claims) return "";
  return firstString(claims, [["https://api.openai.com/auth", "chatgpt_account_id"]]);
}

function claimUserId(claims: JsonRecord | null): string {
  if (!claims) return "";
  return firstString(claims, [
    ["https://api.openai.com/auth", "chatgpt_user_id"],
    ["https://api.openai.com/auth", "user_id"],
    ["sub"],
  ]);
}

function boundedPercentString(value: unknown, fallback: string): string | null {
  if (value === undefined || value === null || value === "") return fallback;
  const parsed = Number(value);
  return Number.isInteger(parsed) && parsed >= 1 && parsed <= 100 ? String(parsed) : null;
}

function stringArray(value: unknown): string[] {
  if (!Array.isArray(value)) return [];
  return value.map((item) => stringValue(item)).filter((item) => Boolean(item));
}

function booleanValue(value: unknown, fallback: boolean): boolean {
  return typeof value === "boolean" ? value : fallback;
}

function numberValue(value: unknown): number | null {
  const parsed = Number(value);
  return Number.isInteger(parsed) && parsed > 0 ? parsed : null;
}

function stringValue(value: unknown): string {
  return typeof value === "string" ? value.trim() : "";
}

function isRecord(value: unknown): value is JsonRecord {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function fileStem(value: string): string {
  return value.replace(/\.json$/i, "").trim();
}

function formatHost(host: string): string {
  return host.includes(":") && !host.startsWith("[") ? `[${host}]` : host;
}

export function credentialErrors(
  credential: OAuthCredentialImportDraft,
  validProxyIds: Set<string>,
): string[] {
  const errors = credential.errors.filter(
    (error) =>
      error.startsWith("Duplicate of import row") || error === "Provider does not support import.",
  );
  const threshold = Number(credential.quota_threshold_percent);
  if (!credential.label.trim()) errors.push("Label is required.");
  if (!credential.access_token.trim()) errors.push("Access token is required.");
  if (!credential.refresh_token.trim()) errors.push("Refresh token is required.");
  if (!Number.isInteger(threshold) || threshold < 1 || threshold > 100) {
    errors.push("Quota threshold must be from 1 to 100.");
  }
  if (credential.proxy_id && !validProxyIds.has(credential.proxy_id)) {
    errors.push("The assigned proxy is missing or disabled.");
  }
  return [...new Set(errors)];
}

export function credentialWarnings(
  credential: OAuthCredentialImportDraft,
  importedProxies: ImportedProxyDraft[],
): string[] {
  const warnings = [...credential.warnings];
  if (
    credential.source_proxy_key &&
    !credential.proxy_id &&
    importedProxies.some((proxy) => proxy.source_key === credential.source_proxy_key)
  ) {
    warnings.push("The source proxy is not mapped. Validation will connect directly.");
  }
  return [...new Set(warnings)];
}

export function matchExistingProxy(
  imported: ImportedProxyDraft,
  existing: ProxyView[],
): ProxyView | undefined {
  const matches = existing.filter((proxy) => proxy.proxy_url === imported.proxy_url);
  const match = matches.length === 1 ? matches[0] : matches.find((p) => p.name === imported.name);
  return match?.enabled ? match : undefined;
}

export function oauthImportError(
  provider: string,
  error: unknown,
  t: (key: string, values?: Record<string, string | number>) => string,
): string {
  if (error instanceof ApiError) {
    switch (
      error.code?.startsWith(`${provider}_`) ? error.code.slice(provider.length + 1) : error.code
    ) {
      case "account_changed":
        return t("The supplied workspace or user ID does not match the token.");
      case "network_policy_invalid":
        return t("The selected outbound proxy is unavailable.");
      case "refresh_token_invalid":
        return t("The refresh token is no longer valid.");
      case "models_invalid":
        return t("The account returned no supported models.");
      case "credential_invalid":
        return t("The credential tokens are invalid.");
    }
    return error.message;
  }
  return error instanceof Error ? error.message : t("Import failed");
}
