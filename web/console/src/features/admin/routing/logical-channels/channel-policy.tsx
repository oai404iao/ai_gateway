import { useController, type UseFormReturn } from "react-hook-form";
import type { LogicalChannelView } from "@/api/types";
import { useI18n } from "@/app/i18n";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Field,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
  FieldLegend,
  FieldSet,
} from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import { clientKinds, type FormValues } from "./channel-form";

type Policy = Pick<
  LogicalChannelView,
  | "allowed_clients"
  | "lock_session"
  | "upstream_session_header"
  | "filter_client_metadata"
  | "upstream_user_agent"
>;
const names = {
  codex: "Codex",
  claude_code: "Claude Code",
  opencode: "OpenCode",
  pi: "Pi",
  grok_build: "Grok Build",
  zcode: "ZCode",
  omp: "OMP",
  dsh: "DSH",
  other: "Other",
} satisfies Record<Policy["allowed_clients"][number], string>;

export function ChannelPolicySummary({ channel, codex }: { channel: Policy; codex: boolean }) {
  const { t } = useI18n();
  const userAgent = codex ? t("Codex identity") : channel.upstream_user_agent;
  const defaultPolicy =
    !channel.allowed_clients.length &&
    !channel.lock_session &&
    !channel.upstream_session_header &&
    !channel.filter_client_metadata &&
    !userAgent;
  const policy = (
    <div className="flex min-w-40 flex-col gap-1 text-xs wrap-anywhere whitespace-normal">
      <span>
        {channel.allowed_clients.length
          ? channel.allowed_clients.map((kind) => t(names[kind])).join(", ")
          : t("Unrestricted clients")}
      </span>
      <span className="text-muted-foreground">
        {t(channel.lock_session ? "Lock on entry" : "No new locks")}
        {channel.upstream_session_header && ` · ${channel.upstream_session_header}`}
      </span>
      <span className="text-muted-foreground">
        {t(channel.filter_client_metadata ? "Metadata filtering on" : "Metadata filtering off")}
      </span>
      {userAgent && (
        <span className="line-clamp-2 max-w-64 text-muted-foreground" title={userAgent}>
          UA: {userAgent}
        </span>
      )}
    </div>
  );
  if (!defaultPolicy) return policy;
  return (
    <details data-row-click-ignore className="text-xs text-muted-foreground">
      <summary className="cursor-pointer">{t("Default policy")}</summary>
      {policy}
    </details>
  );
}

export function ChannelPolicyFields({
  form,
  codex,
}: {
  form: UseFormReturn<FormValues>;
  codex: boolean;
}) {
  const { t } = useI18n();
  const {
    field: clients,
    fieldState: { error },
  } = useController({ control: form.control, name: "allowed_clients" });
  const { field: lock } = useController({ control: form.control, name: "lock_session" });
  const { field: filter } = useController({
    control: form.control,
    name: "filter_client_metadata",
  });
  const selected = clients.value;
  const headerError = form.formState.errors.upstream_session_header;
  const uaError = form.formState.errors.upstream_user_agent;
  return (
    <>
      <FieldSet className="min-w-0 gap-2">
        <FieldLegend variant="label" id="client-scope">
          {t("Client scope")}
        </FieldLegend>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <ToggleGroup
            aria-labelledby="client-scope"
            variant="outline"
            value={[selected === null ? "all" : "selected"]}
            onValueChange={([mode]) => {
              if (mode) clients.onChange(mode === "all" ? null : []);
            }}
          >
            <ToggleGroupItem value="all">{t("Unrestricted")}</ToggleGroupItem>
            <ToggleGroupItem value="selected">{t("Selected clients")}</ToggleGroupItem>
          </ToggleGroup>
          {selected !== null && (
            <Button
              type="button"
              variant="ghost"
              size="xs"
              disabled={selected.length === clientKinds.options.length}
              onClick={() => clients.onChange(clientKinds.options)}
            >
              {t("Select all")}
            </Button>
          )}
        </div>
        {selected !== null && (
          <>
            <FieldGroup className="grid grid-cols-2 gap-1 @md/field-group:grid-cols-3">
              {clientKinds.options.map((kind, index) => (
                <Field key={kind} orientation="horizontal" data-invalid={Boolean(error)}>
                  <Checkbox
                    id={`client-${kind}`}
                    ref={index === 0 ? clients.ref : undefined}
                    aria-invalid={Boolean(error)}
                    aria-describedby={error ? "client-scope-error" : undefined}
                    checked={selected.includes(kind)}
                    onCheckedChange={(checked) =>
                      clients.onChange(
                        clientKinds.options.filter((option) =>
                          option === kind ? checked : selected.includes(option),
                        ),
                      )
                    }
                  />
                  <FieldLabel className="min-h-9" htmlFor={`client-${kind}`}>
                    {t(names[kind])}
                  </FieldLabel>
                </Field>
              ))}
            </FieldGroup>
            <FieldError id="client-scope-error" errors={[error]} />
            <FieldDescription>
              {t(
                "Other covers unrecognized clients only. Selecting all excludes future clients and conflicting client signals.",
              )}
            </FieldDescription>
          </>
        )}
      </FieldSet>
      <Field>
        <div className="flex items-center justify-between gap-3">
          <FieldLabel htmlFor="channel-lock">
            {t("Lock sessions to this channel on entry")}
          </FieldLabel>
          <Switch
            id="channel-lock"
            checked={lock.value}
            onCheckedChange={lock.onChange}
            aria-describedby="channel-lock-hint"
          />
        </div>
        <FieldDescription id="channel-lock-hint">
          {t(
            lock.value
              ? "Rejects requests without a session ID and binds new sessions to this channel."
              : "When enabled, binds incoming sessions to this channel and requires a session ID.",
          )}
        </FieldDescription>
      </Field>
      <Field data-invalid={Boolean(headerError)}>
        <FieldLabel htmlFor="channel-session-header">{t("Upstream session header")}</FieldLabel>
        <Input
          id="channel-session-header"
          {...form.register("upstream_session_header")}
          autoCapitalize="none"
          autoCorrect="off"
          spellCheck={false}
          aria-invalid={Boolean(headerError)}
          aria-describedby={
            headerError ? "channel-header-hint channel-header-error" : "channel-header-hint"
          }
          placeholder="X-Session-Id"
        />
        <FieldError id="channel-header-error" errors={[headerError]} />
        <FieldDescription id="channel-header-hint">
          {t("Optional header name for forwarding the session ID upstream.")}
        </FieldDescription>
      </Field>
      <Field>
        <div className="flex items-center justify-between gap-3">
          <FieldLabel htmlFor="channel-filter-metadata">{t("Filter client metadata")}</FieldLabel>
          <Switch
            id="channel-filter-metadata"
            checked={filter.value}
            onCheckedChange={filter.onChange}
            aria-describedby="channel-filter-hint"
          />
        </div>
        <FieldDescription id="channel-filter-hint">
          {t(
            codex
              ? "Strips non-essential client tracing metadata while keeping required Codex protocol fields."
              : "Strips client session and tracing metadata before forwarding requests on this channel.",
          )}
        </FieldDescription>
      </Field>
      <Field data-invalid={Boolean(uaError)}>
        <FieldLabel htmlFor="channel-ua">{t("Upstream User-Agent")}</FieldLabel>
        <Textarea
          id="channel-ua"
          rows={1}
          className="min-h-8 py-1"
          disabled={codex}
          {...form.register("upstream_user_agent")}
          autoCapitalize="none"
          autoCorrect="off"
          spellCheck={false}
          aria-invalid={Boolean(uaError)}
          aria-describedby={uaError ? "channel-ua-hint channel-ua-error" : "channel-ua-hint"}
        />
        <FieldError id="channel-ua-error" errors={[uaError]} />
        <FieldDescription id="channel-ua-hint">
          {t(
            codex
              ? "Codex always uses the User-Agent configured in Codex identity."
              : "Optional User-Agent override sent upstream. Leave blank to keep default rules.",
          )}
        </FieldDescription>
      </Field>
    </>
  );
}
