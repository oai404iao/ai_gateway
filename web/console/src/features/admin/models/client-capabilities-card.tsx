import { useId, useState } from "react";
import type { UseFormReturn } from "react-hook-form";
import { Controller } from "react-hook-form";
import { ChevronDown } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import { useI18n } from "@/app/i18n";
import { cn } from "@/lib/utils";
import type { PricingForm, TriStateBool } from "./model-pricing-schema";

export function ClientCapabilitiesCard({
  form,
  defaultOpen = false,
}: {
  form: UseFormReturn<PricingForm>;
  defaultOpen?: boolean;
}) {
  const { t } = useI18n();
  const panelId = useId();
  const [open, setOpen] = useState(defaultOpen);
  const errors = form.formState.errors.client_capabilities;
  const hasError = Boolean(errors && Object.keys(errors).length > 0);
  const expanded = open || hasError;

  return (
    <Card variant="section" className="min-w-0 lg:col-start-1 lg:row-start-4">
      <CardHeader>
        <div className="flex items-start justify-between gap-2">
          <div className="min-w-0">
            <CardTitle>{t("Codex / Client capabilities overrides")}</CardTitle>
            <CardDescription>
              {t(
                "Optional overrides for Codex /v1/models metadata. Leave fields blank or Auto to use automatic routing derivation and model-family defaults.",
              )}
            </CardDescription>
          </div>
          <Button
            type="button"
            variant="ghost"
            size="sm"
            aria-expanded={expanded}
            aria-controls={panelId}
            onClick={() => setOpen((current) => !current)}
          >
            {expanded ? t("Collapse") : t("Expand")}
            <ChevronDown
              data-icon="inline-end"
              className={cn("transition-transform", expanded && "rotate-180")}
            />
          </Button>
        </div>
      </CardHeader>
      <CardContent id={panelId} className={cn(!expanded && "hidden")}>
        <FieldGroup className="grid gap-5 md:grid-cols-2">
          <Field data-invalid={Boolean(errors?.context_window)}>
            <FieldLabel htmlFor="cap_context_window">{t("Context window")}</FieldLabel>
            <Input
              id="cap_context_window"
              type="text"
              inputMode="numeric"
              placeholder="272000"
              aria-invalid={Boolean(errors?.context_window)}
              {...form.register("client_capabilities.context_window")}
            />
            {errors?.context_window ? (
              <FieldError>{t(errors.context_window.message ?? "")}</FieldError>
            ) : null}
          </Field>

          <Field data-invalid={Boolean(errors?.effective_context_window_percent)}>
            <FieldLabel htmlFor="cap_effective_context_window_percent">
              {t("Effective context window (%)")}
            </FieldLabel>
            <Input
              id="cap_effective_context_window_percent"
              type="text"
              inputMode="numeric"
              placeholder="95"
              aria-invalid={Boolean(errors?.effective_context_window_percent)}
              {...form.register("client_capabilities.effective_context_window_percent")}
            />
            {errors?.effective_context_window_percent ? (
              <FieldError>{t(errors.effective_context_window_percent.message ?? "")}</FieldError>
            ) : null}
          </Field>

          <Field data-invalid={Boolean(errors?.default_reasoning_level)}>
            <FieldLabel htmlFor="cap_default_reasoning_level">
              {t("Default reasoning level")}
            </FieldLabel>
            <Input
              id="cap_default_reasoning_level"
              placeholder="medium"
              aria-invalid={Boolean(errors?.default_reasoning_level)}
              {...form.register("client_capabilities.default_reasoning_level")}
            />
            {errors?.default_reasoning_level ? (
              <FieldError>{t(errors.default_reasoning_level.message ?? "")}</FieldError>
            ) : null}
          </Field>

          <Field data-invalid={Boolean(errors?.default_service_tier)}>
            <FieldLabel htmlFor="cap_default_service_tier">{t("Default service tier")}</FieldLabel>
            <Input
              id="cap_default_service_tier"
              className="font-mono"
              placeholder="default"
              aria-invalid={Boolean(errors?.default_service_tier)}
              {...form.register("client_capabilities.default_service_tier")}
            />
            {errors?.default_service_tier ? (
              <FieldError>{t(errors.default_service_tier.message ?? "")}</FieldError>
            ) : null}
          </Field>

          <Controller
            control={form.control}
            name="client_capabilities.prefer_websockets"
            render={({ field }) => (
              <Field>
                <FieldLabel>{t("Prefer WebSockets")}</FieldLabel>
                <ToggleGroup
                  variant="outline"
                  size="sm"
                  value={[field.value]}
                  onValueChange={(values) => {
                    const next = values[0] as TriStateBool | undefined;
                    if (next) field.onChange(next);
                  }}
                  aria-label={t("Prefer WebSockets")}
                >
                  <ToggleGroupItem value="auto">{t("Auto")}</ToggleGroupItem>
                  <ToggleGroupItem value="true">{t("Enabled")}</ToggleGroupItem>
                  <ToggleGroupItem value="false">{t("Disabled")}</ToggleGroupItem>
                </ToggleGroup>
                <FieldDescription>
                  {t("Auto derives true when this API key has an enabled responses-ws route.")}
                </FieldDescription>
              </Field>
            )}
          />

          <Controller
            control={form.control}
            name="client_capabilities.use_responses_lite"
            render={({ field }) => (
              <Field>
                <FieldLabel>{t("Use responses lite")}</FieldLabel>
                <ToggleGroup
                  variant="outline"
                  size="sm"
                  value={[field.value]}
                  onValueChange={(values) => {
                    const next = values[0] as TriStateBool | undefined;
                    if (next) field.onChange(next);
                  }}
                  aria-label={t("Use responses lite")}
                >
                  <ToggleGroupItem value="auto">{t("Auto")}</ToggleGroupItem>
                  <ToggleGroupItem value="true">{t("Enabled")}</ToggleGroupItem>
                  <ToggleGroupItem value="false">{t("Disabled")}</ToggleGroupItem>
                </ToggleGroup>
              </Field>
            )}
          />

          <Field data-invalid={Boolean(errors?.shell_type)}>
            <FieldLabel htmlFor="cap_shell_type">{t("Shell type")}</FieldLabel>
            <Input
              id="cap_shell_type"
              placeholder="shell_command"
              aria-invalid={Boolean(errors?.shell_type)}
              {...form.register("client_capabilities.shell_type")}
            />
          </Field>

          <Field data-invalid={Boolean(errors?.apply_patch_tool_type)}>
            <FieldLabel htmlFor="cap_apply_patch_tool_type">
              {t("Apply patch tool type")}
            </FieldLabel>
            <Input
              id="cap_apply_patch_tool_type"
              placeholder="freeform"
              aria-invalid={Boolean(errors?.apply_patch_tool_type)}
              {...form.register("client_capabilities.apply_patch_tool_type")}
            />
          </Field>

          <Field data-invalid={Boolean(errors?.web_search_tool_type)}>
            <FieldLabel htmlFor="cap_web_search_tool_type">{t("Web search tool type")}</FieldLabel>
            <Input
              id="cap_web_search_tool_type"
              placeholder="text_and_image"
              aria-invalid={Boolean(errors?.web_search_tool_type)}
              {...form.register("client_capabilities.web_search_tool_type")}
            />
          </Field>

          <Field data-invalid={Boolean(errors?.input_modalities)}>
            <FieldLabel htmlFor="cap_input_modalities">{t("Input modalities")}</FieldLabel>
            <Input
              id="cap_input_modalities"
              placeholder="text, image"
              aria-invalid={Boolean(errors?.input_modalities)}
              {...form.register("client_capabilities.input_modalities")}
            />
            <FieldDescription>{t("Comma-separated list, e.g. text, image.")}</FieldDescription>
          </Field>

          <Field className="md:col-span-2" data-invalid={Boolean(errors?.description)}>
            <FieldLabel htmlFor="cap_description">{t("Client model description")}</FieldLabel>
            <Input
              id="cap_description"
              aria-invalid={Boolean(errors?.description)}
              {...form.register("client_capabilities.description")}
            />
            {errors?.description ? (
              <FieldError>{t(errors.description.message ?? "")}</FieldError>
            ) : null}
          </Field>
        </FieldGroup>
      </CardContent>
    </Card>
  );
}
