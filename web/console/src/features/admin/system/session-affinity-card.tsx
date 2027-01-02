import { settingsLabels } from "./settings-labels";
import { useState } from "react";
import {
  ArrowDownIcon,
  ArrowUpIcon,
  EraserIcon,
  PencilIcon,
  PlusIcon,
  SparklesIcon,
  Trash2Icon,
} from "lucide-react";
import { toast } from "sonner";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader } from "@/components/ui/card";
import { Dialog } from "@/components/ui/dialog";
import { EmptyState } from "@/components/shared/empty-state";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/ui/table";
import { ConfirmDialog } from "@/components/shared/confirm-dialog";
import { useClearSessionAffinityCache, useSessionAffinityCache } from "@/features/admin/api";
import { formatInteger } from "@/lib/formatters";
import { useI18n } from "@/app/i18n";
import { apiFormatLabel } from "@/lib/permissions";
import type { SystemSessionAffinitySettings } from "@/api/types";
import { AffinityRuleEditor } from "./affinity-rule-editor";
import { codexRule, moveItem } from "./session-affinity-rules";
import type { SettingsFormProps } from "./settings-fields";

export function SessionAffinityCard({ form, fieldsLocked }: SettingsFormProps) {
  const value = form.watch("session_affinity");
  const errors = form.formState.errors.session_affinity;
  const { t } = useI18n();
  const [editor, setEditor] = useState<number | "new" | null>(null);
  const [cacheClearTarget, setCacheClearTarget] = useState<{
    ruleName?: string;
  } | null>(null);
  const cache = useSessionAffinityCache();
  const clearCache = useClearSessionAffinityCache();
  const cacheCounts = new Map(cache.data?.rules.map((rule) => [rule.name, rule.entries]) ?? []);

  const update = (patch: Partial<SystemSessionAffinitySettings>) =>
    form.setValue(
      "session_affinity",
      { ...value, ...patch },
      { shouldDirty: true, shouldValidate: true },
    );

  const confirmClearCache = () => {
    const target = cacheClearTarget;
    if (!target) return;
    setCacheClearTarget(null);
    clearCache.mutate(target.ruleName, {
      onSuccess: (response) => {
        toast.success(
          t("Cleared {count} cached entries.", {
            count: response.cleared_entries,
          }),
        );
      },
      onError: (error) => {
        toast.error(error instanceof Error ? error.message : t("Request failed"));
      },
    });
  };

  return (
    <>
      <Card variant="section">
        <CardHeader>
          <CardDescription>
            {t(
              "Soft affinity applies only within the best available tier. Strict sessions stay on the original capability and model even when a higher tier recovers. Missing grants, exhausted quota or cooldown can still block them.",
            )}
          </CardDescription>
        </CardHeader>
        <CardContent>
          <FieldGroup className="grid gap-5 xl:grid-cols-2">
            <Field className="xl:col-span-2" orientation="horizontal">
              <FieldContent>
                <FieldLabel htmlFor="session_affinity_enabled">
                  {t(settingsLabels["session_affinity.enabled"])}
                </FieldLabel>
              </FieldContent>
              <Switch
                disabled={fieldsLocked}
                id="session_affinity_enabled"
                checked={value.enabled}
                onCheckedChange={(checked) => update({ enabled: Boolean(checked) })}
              />
            </Field>

            <Field data-invalid={Boolean(errors?.max_entries)}>
              <FieldLabel htmlFor="session_affinity_max_entries">
                {t(settingsLabels["session_affinity.max_entries"])}
              </FieldLabel>
              <Input
                id="session_affinity_max_entries"
                type="number"
                min={1}
                max={1_000_000}
                value={Number.isNaN(value.max_entries) ? "" : value.max_entries}
                aria-invalid={Boolean(errors?.max_entries)}
                onChange={(event) => update({ max_entries: event.target.valueAsNumber })}
              />
              <FieldError>{errors?.max_entries?.message}</FieldError>
            </Field>

            <Field data-invalid={Boolean(errors?.default_ttl_seconds)}>
              <FieldLabel htmlFor="session_affinity_default_ttl">
                {t(settingsLabels["session_affinity.default_ttl_seconds"])}
              </FieldLabel>
              <Input
                id="session_affinity_default_ttl"
                type="number"
                min={1}
                max={604_800}
                value={Number.isNaN(value.default_ttl_seconds) ? "" : value.default_ttl_seconds}
                aria-invalid={Boolean(errors?.default_ttl_seconds)}
                onChange={(event) => update({ default_ttl_seconds: event.target.valueAsNumber })}
              />
              <FieldDescription>
                {t("Successful requests refresh the matched rule's TTL.")}
              </FieldDescription>
              <FieldError>{errors?.default_ttl_seconds?.message}</FieldError>
            </Field>

            <Field className="xl:col-span-2" data-invalid={Boolean(errors?.rules)}>
              <div className="flex flex-wrap items-center justify-between gap-2">
                <div className="flex flex-col gap-1">
                  <FieldLabel>{t(settingsLabels["session_affinity.rules"])}</FieldLabel>
                  <FieldDescription>
                    {t("Rules are evaluated from top to bottom; the first extracted key wins.")}
                  </FieldDescription>
                </div>
                <div className="flex flex-wrap gap-2">
                  <Button
                    type="button"
                    variant="outline"
                    disabled={clearCache.isPending || (cache.data?.total_entries ?? 0) === 0}
                    onClick={() => setCacheClearTarget({})}
                  >
                    <EraserIcon data-icon="inline-start" />
                    {t("Clear all cache ({count})", {
                      count: cache.data?.total_entries ?? 0,
                    })}
                  </Button>
                  <Button
                    type="button"
                    variant="outline"
                    disabled={value.rules.length >= 64}
                    onClick={() => update({ rules: [...value.rules, codexRule(value.rules)] })}
                  >
                    <SparklesIcon data-icon="inline-start" />
                    {t("Add Codex template")}
                  </Button>
                  <Button
                    type="button"
                    disabled={value.rules.length >= 64}
                    onClick={() => setEditor("new")}
                  >
                    <PlusIcon data-icon="inline-start" />
                    {t("Add rule")}
                  </Button>
                </div>
              </div>

              {value.rules.length === 0 ? (
                <EmptyState
                  title={t("No affinity rules")}
                  description={t("Add a rule or start from the Codex Responses template.")}
                />
              ) : (
                <Table className="min-w-max">
                  <TableHeader>
                    <TableRow>
                      <TableHead>{t("Rule")}</TableHead>
                      <TableHead>{t("Formats")}</TableHead>
                      <TableHead>{t("Key sources")}</TableHead>
                      <TableHead>{t("TTL")}</TableHead>
                      <TableHead>{t("Valid cache entries")}</TableHead>
                      <TableHead pinned>{t("Actions")}</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {value.rules.map((rule, index) => (
                      <TableRow key={`${rule.name}-${index}`}>
                        <TableCell>
                          <div className="flex items-center gap-2">
                            <span>{rule.name}</span>
                            <Badge variant={rule.enabled ? "default" : "secondary"}>
                              {t(rule.enabled ? "Enabled" : "Disabled")}
                            </Badge>
                          </div>
                        </TableCell>
                        <TableCell>
                          <div className="flex flex-wrap gap-1">
                            {rule.api_formats.map((format) => (
                              <Badge key={format} variant="outline">
                                {t(apiFormatLabel(format))}
                              </Badge>
                            ))}
                          </div>
                        </TableCell>
                        <TableCell>{rule.key_sources.length}</TableCell>
                        <TableCell>
                          {rule.ttl_seconds === null ? t("Default") : `${rule.ttl_seconds}s`}
                        </TableCell>
                        <TableCell>
                          <Badge variant="secondary" className="tabular-nums">
                            {cache.isLoading ? "…" : formatInteger(cacheCounts.get(rule.name) ?? 0)}
                          </Badge>
                        </TableCell>
                        <TableCell pinned>
                          <div className="ml-auto flex flex-wrap justify-end gap-1 max-sm:w-24 sm:flex-nowrap">
                            <Button
                              type="button"
                              variant="ghost"
                              size="icon-sm"
                              aria-label={t("Clear cache for {name}", {
                                name: rule.name,
                              })}
                              disabled={
                                clearCache.isPending || (cacheCounts.get(rule.name) ?? 0) === 0
                              }
                              onClick={() => setCacheClearTarget({ ruleName: rule.name })}
                            >
                              <EraserIcon />
                            </Button>
                            <Button
                              type="button"
                              variant="ghost"
                              size="icon-sm"
                              aria-label={t("Move rule up")}
                              disabled={index === 0}
                              onClick={() => update({ rules: moveItem(value.rules, index, -1) })}
                            >
                              <ArrowUpIcon />
                            </Button>
                            <Button
                              type="button"
                              variant="ghost"
                              size="icon-sm"
                              aria-label={t("Move rule down")}
                              disabled={index === value.rules.length - 1}
                              onClick={() => update({ rules: moveItem(value.rules, index, 1) })}
                            >
                              <ArrowDownIcon />
                            </Button>
                            <Button
                              type="button"
                              variant="ghost"
                              size="icon-sm"
                              aria-label={t("Edit rule")}
                              onClick={() => setEditor(index)}
                            >
                              <PencilIcon />
                            </Button>
                            <Button
                              type="button"
                              variant="ghost"
                              size="icon-sm"
                              aria-label={t("Delete rule")}
                              onClick={() =>
                                update({
                                  rules: value.rules.filter((_, ruleIndex) => ruleIndex !== index),
                                })
                              }
                            >
                              <Trash2Icon />
                            </Button>
                          </div>
                        </TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              )}
              <FieldError>{errors?.rules?.message}</FieldError>
            </Field>
          </FieldGroup>
        </CardContent>
      </Card>

      <Dialog
        open={editor !== null}
        onOpenChange={(open) => {
          if (!open) setEditor(null);
        }}
      >
        {editor !== null && (
          <AffinityRuleEditor
            rules={value.rules}
            editingIndex={editor === "new" ? null : editor}
            onSave={(rules) => {
              update({ rules });
              setEditor(null);
            }}
          />
        )}
      </Dialog>

      <ConfirmDialog
        open={cacheClearTarget !== null}
        onOpenChange={(open) => {
          if (!open) setCacheClearTarget(null);
        }}
        title={t("Clear session affinity cache?")}
        description={
          cacheClearTarget?.ruleName
            ? t("This clears all valid cached bindings for rule {name}.", {
                name: cacheClearTarget.ruleName,
              })
            : t("This clears every valid session affinity binding in this process.")
        }
        confirmLabel={t("Clear cache")}
        destructive
        onConfirm={confirmClearCache}
      />
    </>
  );
}
