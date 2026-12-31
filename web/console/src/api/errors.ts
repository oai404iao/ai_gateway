import type { ErrorBody } from "@/api/types";
import { translate } from "@/app/i18n";

export interface ApiErrorOptions {
  fieldErrors?: Record<string, string>;
  details?: unknown;
}

/** A typed Console API failure carrying the HTTP status and server message. */
export class ApiError extends Error {
  readonly status: number;
  readonly code: string;
  readonly fieldErrors?: Record<string, string>;
  readonly details?: unknown;

  constructor(status: number, code: string, message?: string, options?: ApiErrorOptions) {
    super(message ?? code);
    this.name = "ApiError";
    this.status = status;
    this.code = code;
    this.fieldErrors = options?.fieldErrors;
    this.details = options?.details;
  }

  /** True for 409 optimistic-concurrency conflicts and 412 precondition failures. */
  get isConflict(): boolean {
    return this.status === 409 || this.status === 412;
  }

  get isUnauthorized(): boolean {
    return this.status === 401;
  }

  get isForbidden(): boolean {
    return this.status === 403;
  }

  get isNotFound(): boolean {
    return this.status === 404;
  }

  get isValidation(): boolean {
    return this.status === 422;
  }
}

function parseFieldErrors(value: unknown): Record<string, string> | undefined {
  if (!value || typeof value !== "object" || Array.isArray(value)) return undefined;
  const entries = Object.entries(value as Record<string, unknown>).filter(
    (entry): entry is [string, string] => typeof entry[1] === "string",
  );
  return entries.length > 0 ? Object.fromEntries(entries) : undefined;
}

export async function readApiError(response: Response): Promise<ApiError> {
  let code = response.statusText || `HTTP ${response.status}`;
  let fieldErrors: Record<string, string> | undefined;
  let details: unknown;
  try {
    const body = (await response.clone().json()) as
      | (ErrorBody & { field_errors?: unknown; details?: unknown })
      | null;
    if (body && typeof body === "object") {
      if (typeof body.error === "string") code = body.error;
      fieldErrors = parseFieldErrors(body.field_errors);
      if ("details" in body && body.details !== undefined) {
        details = body.details;
      } else if ("stage" in body || "line" in body) {
        details = body;
      }
    }
  } catch {
    // Non-JSON error body; keep the status text.
  }
  const outcome = response.headers.get("X-Configuration-Outcome");
  const message =
    outcome === "unknown"
      ? translate("Commit outcome unknown. Verify the database before restarting. Do not resubmit.")
      : outcome === "pending"
        ? translate("Committed but not applied. Reload after fixing the configuration.")
        : outcome === "not_committed"
          ? `${translate("Not committed")}: ${code}`
          : code;
  return new ApiError(response.status, code, message, { fieldErrors, details });
}

/** Safe, actionable copy for control-plane mutations with known error codes. */
export function controlPlaneMutationErrorMessage(error: unknown, fallback = "Save failed"): string {
  if (error instanceof ApiError && error.code === "routing_dependency_invalid") {
    return translate(
      "Save blocked: the routing graph contains a missing, cross-format, or otherwise structurally invalid dependency.",
    );
  }
  return error instanceof Error ? error.message : fallback;
}

/** A network-level failure (DNS, CORS, offline) with no HTTP status. */
export class NetworkError extends Error {
  readonly cause?: unknown;

  constructor(message: string, cause?: unknown) {
    super(message);
    this.name = "NetworkError";
    this.cause = cause;
  }
}
