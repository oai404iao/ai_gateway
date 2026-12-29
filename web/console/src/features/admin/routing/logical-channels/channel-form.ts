import { z } from "zod";
import type {
  LogicalChannelUpdateInput,
  LogicalChannelView,
  UpstreamCredentialView,
} from "@/api/types";

export const NONE = "__none__";
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

export const clientKinds = z.enum([
  "codex",
  "claude_code",
  "opencode",
  "pi",
  "grok_build",
  "zcode",
  "omp",
  "dsh",
  "other",
]);

const schema = z.object({
  group_id: z.string().regex(UUID, "invalid"),
  access_id: z.string().regex(UUID, "invalid"),
  credential_id: z.string().refine((value) => value === NONE || UUID.test(value), "invalid"),
  name: z.string().trim().min(1).max(100),
  enabled: z.boolean(),
  allow_extra_credits: z.boolean(),
  allowed_clients: z.array(clientKinds).min(1, "Select at least one client.").nullable(),
  lock_session: z.boolean(),
  upstream_session_header: z
    .string()
    .regex(
      /^[!#$%&'*+.^_`|~A-Za-z0-9-]*$/,
      "Enter a header name without spaces, a colon or a value.",
    ),
  filter_client_metadata: z.boolean(),
  upstream_user_agent: z
    .string()
    .regex(
      /^[ \t]*([!-~][ -~]{0,1023}[ \t]*)?$/,
      "Use one line of up to 1024 printable ASCII characters.",
    )
    .trim(),
});

export function channelSchema(credentials: UpstreamCredentialView[] = []) {
  return schema.refine(
    ({ credential_id, upstream_user_agent }) => {
      if (!upstream_user_agent) return true;
      const credential = credentials.find((item) => item.id === credential_id);
      return (
        credential?.kind !== "header" || credential.header_name?.toLowerCase() !== "user-agent"
      );
    },
    {
      path: ["upstream_user_agent"],
      message:
        "This credential uses User-Agent for authentication. Clear this field or choose another credential.",
    },
  );
}

export type FormValues = z.infer<typeof schema>;

export const defaults: FormValues = {
  group_id: "",
  access_id: "",
  credential_id: NONE,
  name: "",
  enabled: true,
  allow_extra_credits: false,
  allowed_clients: null,
  lock_session: false,
  upstream_session_header: "",
  filter_client_metadata: false,
  upstream_user_agent: "",
};

export function channelValues(channel: LogicalChannelView): FormValues {
  return {
    group_id: channel.group_id,
    access_id: channel.access_id,
    credential_id: channel.credential_id ?? NONE,
    name: channel.name,
    enabled: channel.enabled,
    allow_extra_credits: channel.allow_extra_credits,
    allowed_clients: channel.allowed_clients.length ? channel.allowed_clients : null,
    lock_session: channel.lock_session,
    upstream_session_header: channel.upstream_session_header ?? "",
    filter_client_metadata: channel.filter_client_metadata,
    upstream_user_agent: channel.upstream_user_agent,
  };
}

export function channelInput(values: FormValues): LogicalChannelUpdateInput {
  return {
    ...values,
    credential_id: values.credential_id === NONE ? null : values.credential_id,
    allowed_clients: values.allowed_clients ?? [],
    upstream_session_header: values.upstream_session_header || null,
  };
}
