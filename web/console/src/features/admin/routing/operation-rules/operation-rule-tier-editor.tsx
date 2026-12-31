import { useId, useMemo, useState } from "react";
import { ArrowDown, ArrowUp, Plus, Trash2, X } from "lucide-react";
import type { ChannelCapabilityView, OperationTierInput, SelectionStrategy } from "@/api/types";
import { useI18n } from "@/app/i18n";
import { Button } from "@/components/ui/button";
import { AllocationPath } from "./allocation-path";
import { formatPercentRatio } from "@/lib/formatters";
import {
  Combobox,
  ComboboxCollection,
  ComboboxContent,
  ComboboxEmpty,
  ComboboxGroup,
  ComboboxInput,
  ComboboxItem,
  ComboboxList,
} from "@/components/ui/combobox";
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
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { SELECTION_STRATEGIES, routeLabel, selectionStrategyLabel } from "@/lib/permissions";

const WEIGHT_SEGMENT_COLORS = [
  "var(--chart-1)",
  "var(--chart-2)",
  "var(--chart-3)",
  "var(--chart-4)",
] as const;

type RouteCandidate = OperationTierInput["candidates"][number];

interface OperationRuleTierEditorProps {
  source?: ChannelCapabilityView["settings"]["operation"];
  value: OperationTierInput[];
  capabilities: ChannelCapabilityView[];
  availableIds: ReadonlySet<string>;
  channelNames: Map<string, string>;
  onChange: (value: OperationTierInput[]) => void;
  errorFor: (path: Array<string | number>) => string | undefined;
}

function nextPriority(tiers: OperationTierInput[]): number {
  const used = new Set(tiers.map((tier) => tier.priority));
  let priority = 0;
  while (used.has(priority)) priority += 1;
  return priority;
}

function updateAt<T>(items: T[], index: number, value: T): T[] {
  return items.map((item, itemIndex) => (itemIndex === index ? value : item));
}

function removeAt<T>(items: T[], index: number): T[] {
  return items.filter((_, itemIndex) => itemIndex !== index);
}

export function OperationRuleTierEditor({
  source,
  value,
  capabilities,
  availableIds,
  channelNames,
  onChange,
  errorFor,
}: OperationRuleTierEditorProps) {
  const { t, locale } = useI18n();
  const idPrefix = useId();
  const [selection, setSelection] = useState(0);
  const active = Math.min(selection, value.length - 1);
  const orderedTiers = useMemo(
    () =>
      value
        .map((tier, index) => ({ tier, index }))
        .sort((a, b) => a.tier.priority - b.tier.priority),
    [value],
  );
  const capabilityById = useMemo(
    () => new Map(capabilities.map((capability) => [capability.id, capability])),
    [capabilities],
  );
  const capabilityIds = useMemo(
    () =>
      [...capabilities]
        .sort((left, right) =>
          (channelNames.get(left.channel_id) ?? "").localeCompare(
            channelNames.get(right.channel_id) ?? "",
          ),
        )
        .map((capability) => capability.id),
    [capabilities, channelNames],
  );
  const unavailable = (id: string) => !availableIds.has(id);
  const capabilityLabel = (capability: ChannelCapabilityView) =>
    `${channelNames.get(capability.channel_id) ?? t("Unknown channel")} · ${routeLabel(source ?? capability.settings.operation, capability.settings.operation)}${unavailable(capability.id) ? ` · ${t("Unavailable")}` : capability.settings.enabled ? "" : ` · ${t("Disabled")}`}`;

  const patchTier = (tierIndex: number, partial: Partial<OperationTierInput>) => {
    onChange(updateAt(value, tierIndex, { ...value[tierIndex], ...partial }));
  };

  const moveTier = (tierIndex: number, direction: -1 | 1) => {
    const currentOrderPos = orderedTiers.findIndex((entry) => entry.index === tierIndex);
    const targetOrderPos = currentOrderPos + direction;
    if (currentOrderPos < 0 || targetOrderPos < 0 || targetOrderPos >= orderedTiers.length) {
      return;
    }
    const neighborIndex = orderedTiers[targetOrderPos].index;
    const currentTier = value[tierIndex];
    const neighborTier = value[neighborIndex];
    if (currentTier.priority !== neighborTier.priority) {
      onChange(
        value.map((tier, index) => {
          if (index === tierIndex) return { ...tier, priority: neighborTier.priority };
          if (index === neighborIndex) return { ...tier, priority: currentTier.priority };
          return tier;
        }),
      );
    } else {
      const next = [...value];
      next[tierIndex] = neighborTier;
      next[neighborIndex] = currentTier;
      setSelection(neighborIndex);
      onChange(next);
    }
  };

  const patchCandidate = (
    tierIndex: number,
    candidateIndex: number,
    partial: Partial<RouteCandidate>,
  ) => {
    const tier = value[tierIndex];
    patchTier(tierIndex, {
      candidates: updateAt(tier.candidates, candidateIndex, {
        ...tier.candidates[candidateIndex],
        ...partial,
      }),
    });
  };

  return (
    <FieldSet data-invalid={Boolean(errorFor(["routing_tiers"])) || undefined}>
      <FieldLegend>{t("Operation routing tiers")}</FieldLegend>
      <FieldDescription>
        {t(
          "Start with the lowest numbered tier that has eligible candidates. Within it, prefer a session match, then use the weighted policy. Strict sessions stay on their original candidate across tiers or fail if it is unavailable.",
        )}
      </FieldDescription>
      <div className="@container min-w-0 border-y">
        <div className="grid min-w-0 @min-[42rem]:grid-cols-[minmax(0,1fr)_minmax(19rem,.9fr)]">
          <AllocationPath
            tiers={value}
            active={active}
            onSelect={setSelection}
            errorFor={errorFor}
            controls={`${idPrefix}-properties`}
            channelName={(id) => {
              const capability = capabilityById.get(id);
              return capability
                ? capabilityLabel(capability)
                : t(id ? "Unavailable" : "Choose a capability");
            }}
          />
          {value.map((tier, tierIndex) => {
            if (tierIndex !== active) return null;
            const tierPath = ["routing_tiers", tierIndex];
            const priorityError = errorFor([...tierPath, "priority"]);
            const orderPos = orderedTiers.findIndex((entry) => entry.index === tierIndex);
            const allPositiveWeights = tier.candidates.every((row) => row.weight > 0);
            const totalWeight = allPositiveWeights
              ? tier.candidates.reduce((sum, row) => sum + row.weight, 0)
              : 0;
            return (
              <section
                key={tierIndex}
                id={`${idPrefix}-properties`}
                aria-label={t("Tier properties")}
                className="min-w-0 border-t bg-muted/25 p-3 @min-[42rem]:border-t-0 @min-[42rem]:border-l"
              >
                <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
                  <h3 className="text-sm font-medium">
                    {t("Tier {number}", { number: tierIndex + 1 })} · {t("Tier properties")}
                  </h3>
                  <div className="flex items-center gap-1">
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon-sm"
                      disabled={orderPos <= 0}
                      aria-label={t("Move tier {number} up", { number: tierIndex + 1 })}
                      title={t("Move tier up")}
                      onClick={() => moveTier(tierIndex, -1)}
                    >
                      <ArrowUp aria-hidden="true" />
                    </Button>
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon-sm"
                      disabled={orderPos >= orderedTiers.length - 1}
                      aria-label={t("Move tier {number} down", { number: tierIndex + 1 })}
                      title={t("Move tier down")}
                      onClick={() => moveTier(tierIndex, 1)}
                    >
                      <ArrowDown aria-hidden="true" />
                    </Button>
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon-sm"
                      aria-label={t("Remove tier {number}", { number: tierIndex + 1 })}
                      onClick={() => onChange(removeAt(value, tierIndex))}
                    >
                      <Trash2 data-icon="inline-start" />
                    </Button>
                  </div>
                </div>
                <FieldGroup>
                  <FieldGroup className="grid grid-cols-[minmax(4rem,.65fr)_minmax(0,1.35fr)] gap-2">
                    <Field data-invalid={Boolean(priorityError) || undefined}>
                      <FieldLabel htmlFor={`${idPrefix}-${tierIndex}-priority`}>
                        {t("Priority")}
                      </FieldLabel>
                      <Input
                        id={`${idPrefix}-${tierIndex}-priority`}
                        type="number"
                        min={0}
                        max={2_147_483_647}
                        step={1}
                        value={tier.priority}
                        aria-invalid={Boolean(priorityError)}
                        onChange={(event) =>
                          patchTier(tierIndex, { priority: Number(event.target.value) })
                        }
                      />
                      {priorityError ? <FieldError>{priorityError}</FieldError> : null}
                    </Field>
                    <Field>
                      <FieldLabel>{t("Selection strategy")}</FieldLabel>
                      <Select
                        value={tier.selection_strategy}
                        onValueChange={(strategy) =>
                          patchTier(tierIndex, {
                            selection_strategy: strategy as SelectionStrategy,
                          })
                        }
                      >
                        <SelectTrigger
                          aria-label={t("Selection strategy for tier {number}", {
                            number: tierIndex + 1,
                          })}
                        >
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          <SelectGroup>
                            {SELECTION_STRATEGIES.map((strategy) => (
                              <SelectItem key={strategy} value={strategy}>
                                {selectionStrategyLabel(strategy)}
                              </SelectItem>
                            ))}
                          </SelectGroup>
                        </SelectContent>
                      </Select>
                    </Field>
                  </FieldGroup>

                  <FieldSet
                    data-invalid={Boolean(errorFor([...tierPath, "candidates"])) || undefined}
                  >
                    <FieldLegend className="sr-only">
                      {t("Capability/model candidates")}
                    </FieldLegend>
                    {tier.candidates.length > 0 ? (
                      <div
                        className="flex flex-col gap-1.5 rounded-md border bg-background/80 p-2.5"
                        role="group"
                        aria-label={t("Weight distribution")}
                      >
                        <div className="flex items-center justify-between text-xs text-muted-foreground">
                          <span>{t("Weight distribution")}</span>
                        </div>
                        <div
                          className="flex h-2.5 w-full gap-0.5 overflow-hidden rounded-full bg-muted"
                          aria-hidden="true"
                        >
                          {tier.candidates.map((candidate, candidateIndex) => {
                            const share = totalWeight > 0 ? candidate.weight / totalWeight : 0;
                            const color =
                              WEIGHT_SEGMENT_COLORS[candidateIndex % WEIGHT_SEGMENT_COLORS.length];
                            return (
                              <div
                                key={candidateIndex}
                                className="h-full min-w-0 transition-[width] duration-150 first:rounded-l-full last:rounded-r-full"
                                style={{ width: `${share * 100}%`, backgroundColor: color }}
                              />
                            );
                          })}
                        </div>
                        <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs">
                          {tier.candidates.map((candidate, candidateIndex) => {
                            const share = totalWeight > 0 ? candidate.weight / totalWeight : 0;
                            const color =
                              WEIGHT_SEGMENT_COLORS[candidateIndex % WEIGHT_SEGMENT_COLORS.length];
                            const capability = capabilityById.get(candidate.capability_id);
                            const label =
                              candidate.upstream_model ||
                              (capability ? channelNames.get(capability.channel_id) : undefined) ||
                              t("Candidate {number}", { number: candidateIndex + 1 });
                            return (
                              <span
                                key={candidateIndex}
                                className="inline-flex min-w-0 items-center gap-1.5"
                              >
                                <span
                                  className="size-2 shrink-0 rounded-full"
                                  style={{ backgroundColor: color }}
                                  aria-hidden="true"
                                />
                                <span className="max-w-36 truncate text-muted-foreground">
                                  {label}
                                </span>
                                <span className="font-mono font-medium tabular-nums">
                                  {totalWeight > 0 ? formatPercentRatio(share, { locale }) : "—"}
                                </span>
                              </span>
                            );
                          })}
                        </div>
                      </div>
                    ) : null}
                    <ol className="@container flex flex-col gap-3">
                      {tier.candidates.map((candidate, candidateIndex) => {
                        const candidatePath = [...tierPath, "candidates", candidateIndex];
                        const capability = capabilityById.get(candidate.capability_id);
                        const capabilityError = errorFor([...candidatePath, "capability_id"]);
                        const modelError = errorFor([...candidatePath, "upstream_model"]);
                        const weightError = errorFor([...candidatePath, "weight"]);
                        const duplicate = (capabilityId: string, model: string) =>
                          tier.candidates.some(
                            (entry, index) =>
                              index !== candidateIndex &&
                              entry.capability_id === capabilityId &&
                              entry.upstream_model === model,
                          );
                        const visibleModels = [
                          ...new Set([
                            ...(capability?.settings.available_models ?? []),
                            ...(candidate.upstream_model ? [candidate.upstream_model] : []),
                          ]),
                        ];
                        const rowLabel = { tier: tierIndex + 1, row: candidateIndex + 1 };
                        const rowId = `${idPrefix}-${tierIndex}-${candidateIndex}`;
                        return (
                          <li
                            key={candidateIndex}
                            className="grid min-w-0 grid-cols-[minmax(0,1fr)] items-start gap-2 border-t px-2 py-3 @min-[32rem]:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_5rem_auto]"
                          >
                            <Field data-invalid={Boolean(capabilityError) || undefined}>
                              <FieldLabel htmlFor={`${rowId}-capability`}>
                                {t("Capability")}
                              </FieldLabel>
                              <Combobox
                                items={capabilityIds}
                                value={candidate.capability_id || null}
                                itemToStringLabel={(id) => {
                                  const option = capabilityById.get(id);
                                  return option ? capabilityLabel(option) : t("Unavailable");
                                }}
                                onValueChange={(capabilityId) => {
                                  if (capabilityId === null || unavailable(capabilityId)) return;
                                  const next = capabilityById.get(capabilityId);
                                  patchCandidate(tierIndex, candidateIndex, {
                                    capability_id: capabilityId,
                                    upstream_model:
                                      next?.settings.available_models.includes(
                                        candidate.upstream_model,
                                      ) && !duplicate(capabilityId, candidate.upstream_model)
                                        ? candidate.upstream_model
                                        : "",
                                  });
                                }}
                              >
                                <ComboboxInput
                                  id={`${rowId}-capability`}
                                  aria-label={t("Capability for tier {tier} row {row}", rowLabel)}
                                  aria-invalid={Boolean(capabilityError)}
                                  placeholder={t("Choose a capability")}
                                />
                                <ComboboxContent>
                                  <ComboboxEmpty>{t("No matching capabilities")}</ComboboxEmpty>
                                  <ComboboxList>
                                    <ComboboxGroup>
                                      <ComboboxCollection>
                                        {(capabilityId: string) => {
                                          const option = capabilityById.get(capabilityId)!;
                                          return (
                                            <ComboboxItem
                                              key={capabilityId}
                                              value={capabilityId}
                                              disabled={
                                                unavailable(capabilityId) ||
                                                option.settings.available_models.every((model) =>
                                                  duplicate(capabilityId, model),
                                                )
                                              }
                                            >
                                              <span className="truncate">
                                                {capabilityLabel(option)}
                                              </span>
                                            </ComboboxItem>
                                          );
                                        }}
                                      </ComboboxCollection>
                                    </ComboboxGroup>
                                  </ComboboxList>
                                </ComboboxContent>
                              </Combobox>
                              {capabilityError ? <FieldError>{capabilityError}</FieldError> : null}
                            </Field>
                            <Field data-invalid={Boolean(modelError) || undefined}>
                              <FieldLabel htmlFor={`${rowId}-model`}>
                                {t("Upstream model")}
                              </FieldLabel>
                              <Combobox
                                items={visibleModels}
                                value={candidate.upstream_model || null}
                                disabled={!capability || unavailable(capability.id)}
                                onValueChange={(model) =>
                                  patchCandidate(tierIndex, candidateIndex, {
                                    upstream_model: model ?? "",
                                  })
                                }
                              >
                                <ComboboxInput
                                  id={`${rowId}-model`}
                                  aria-label={t(
                                    "Upstream model for tier {tier} row {row}",
                                    rowLabel,
                                  )}
                                  aria-invalid={Boolean(modelError)}
                                  disabled={!capability || unavailable(capability.id)}
                                  placeholder={
                                    capability
                                      ? t("Choose an upstream model")
                                      : t("Choose a capability first")
                                  }
                                />
                                <ComboboxContent>
                                  <ComboboxEmpty>{t("No matching models")}</ComboboxEmpty>
                                  <ComboboxList>
                                    <ComboboxGroup>
                                      <ComboboxCollection>
                                        {(model: string) => (
                                          <ComboboxItem
                                            key={model}
                                            value={model}
                                            disabled={duplicate(candidate.capability_id, model)}
                                          >
                                            {model}
                                          </ComboboxItem>
                                        )}
                                      </ComboboxCollection>
                                    </ComboboxGroup>
                                  </ComboboxList>
                                </ComboboxContent>
                              </Combobox>
                              {modelError ? <FieldError>{modelError}</FieldError> : null}
                            </Field>
                            <Field data-invalid={Boolean(weightError) || undefined}>
                              <FieldLabel htmlFor={`${rowId}-weight`}>{t("Weight")}</FieldLabel>
                              <Input
                                id={`${rowId}-weight`}
                                type="number"
                                min={1}
                                max={2_147_483_647}
                                step={1}
                                value={candidate.weight}
                                aria-label={t("Weight for tier {tier} row {row}", rowLabel)}
                                aria-invalid={Boolean(weightError)}
                                onChange={(event) =>
                                  patchCandidate(tierIndex, candidateIndex, {
                                    weight: Number(event.target.value),
                                  })
                                }
                              />
                              {weightError ? <FieldError>{weightError}</FieldError> : null}
                            </Field>
                            <Button
                              type="button"
                              variant="ghost"
                              size="sm"
                              className="justify-self-start @min-[32rem]:mt-5"
                              aria-label={t("Remove tier {tier} row {row}", rowLabel)}
                              onClick={() =>
                                patchTier(tierIndex, {
                                  candidates: removeAt(tier.candidates, candidateIndex),
                                })
                              }
                            >
                              <X data-icon="inline-start" />
                              <span className="@min-[32rem]:sr-only">{t("Remove")}</span>
                            </Button>
                          </li>
                        );
                      })}
                    </ol>
                    {tier.candidates.length === 0 ? (
                      <FieldDescription>
                        {t("Add at least one capability/model candidate.")}
                      </FieldDescription>
                    ) : null}
                    {errorFor([...tierPath, "candidates"]) ? (
                      <FieldError>{errorFor([...tierPath, "candidates"])}</FieldError>
                    ) : null}
                    <Button
                      type="button"
                      variant="outline"
                      className="self-start"
                      onClick={() =>
                        patchTier(tierIndex, {
                          candidates: [
                            ...tier.candidates,
                            { capability_id: "", upstream_model: "", weight: 1 },
                          ],
                        })
                      }
                    >
                      <Plus data-icon="inline-start" />
                      {t("Add record")}
                    </Button>
                  </FieldSet>
                </FieldGroup>
              </section>
            );
          })}
        </div>
      </div>
      {errorFor(["routing_tiers"]) ? <FieldError>{errorFor(["routing_tiers"])}</FieldError> : null}
      <Button
        type="button"
        variant="outline"
        className="self-start"
        onClick={() => {
          setSelection(value.length);
          onChange([
            ...value,
            {
              priority: nextPriority(value),
              selection_strategy: "weighted_random",
              candidates: [],
            },
          ]);
        }}
      >
        <Plus data-icon="inline-start" />
        {t("Add routing tier")}
      </Button>
    </FieldSet>
  );
}
