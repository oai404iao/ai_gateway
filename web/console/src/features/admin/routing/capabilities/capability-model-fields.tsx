import { useState } from "react";
import { useWatch, type UseFormReturn } from "react-hook-form";
import { toast } from "sonner";
import { ErrorAlert } from "@/components/shared/async-resource";
import { StringListField } from "@/components/shared/string-list-field";
import { ChannelModelPickerDialog } from "@/features/admin/routing/channels/channel-model-picker-dialog";
import { Button } from "@/components/ui/button";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { controlPlaneMutationErrorMessage } from "@/api/errors";
import { useDiscoverChannelModels } from "@/entities/routing";
import { useModels } from "@/entities/models";
import { useI18n } from "@/app/i18n";
import type { LogicalChannelView, UpstreamAccessView } from "@/api/types";
import { modelDiscoveryInput } from "./model-discovery-input";
import { modelLabel } from "@/features/admin/models/model-label";
import { NONE, isJson, type FormValues } from "./capability-form";

export function AvailableModelsField({
  form,
  channel,
  access,
  canDiscover,
  invalidTransform,
}: {
  form: UseFormReturn<FormValues>;
  channel?: LogicalChannelView;
  access?: UpstreamAccessView;
  canDiscover: boolean;
  invalidTransform: boolean;
}) {
  const { t } = useI18n();
  const availableModels = useWatch({ control: form.control, name: "available_models" });
  const setModels = (models: string[]) =>
    form.setValue("available_models", models, { shouldDirty: true });
  const discover = useDiscoverChannelModels();
  const [pickingModels, setPickingModels] = useState(false);

  const discoverModels = async () => {
    if (!channel || !access || invalidTransform) return;
    const values = form.getValues();
    if (!isJson(values.override_document)) {
      form.setError("override_document", { message: "invalid JSON" });
      return;
    }
    try {
      await discover.mutateAsync(
        modelDiscoveryInput(
          channel,
          access,
          values.operation,
          values.config_template_id || null,
          JSON.parse(values.override_document),
        ),
      );
      setPickingModels(true);
    } catch (error) {
      toast.error(t(controlPlaneMutationErrorMessage(error)));
    }
  };

  return (
    <>
      <StringListField
        id="capability-models"
        label={t("Available models")}
        description={t("Enter one upstream model ID per line.")}
        value={availableModels}
        onChange={setModels}
      />
      {access && canDiscover && (
        <Button
          type="button"
          variant="outline"
          disabled={discover.isPending || invalidTransform}
          onClick={() => void discoverModels()}
        >
          {t("Fetch models")}
        </Button>
      )}
      <ChannelModelPickerDialog
        open={pickingModels}
        onOpenChange={setPickingModels}
        models={discover.data?.models ?? []}
        currentModels={availableModels}
        onApply={setModels}
      />
    </>
  );
}

export function ProbeModelFields({ form }: { form: UseFormReturn<FormValues> }) {
  const { t } = useI18n();
  const pricingModels = useModels();
  const probePriceId = useWatch({ control: form.control, name: "test_pricing_model_id" });
  return (
    <>
      <Field data-invalid={Boolean(form.formState.errors.test_model)}>
        <FieldLabel htmlFor="capability-test-model">{t("Probe test model")}</FieldLabel>
        <Input
          id="capability-test-model"
          {...form.register("test_model")}
          aria-invalid={Boolean(form.formState.errors.test_model)}
        />
      </Field>
      <Field data-invalid={Boolean(form.formState.errors.test_pricing_model_id)}>
        <FieldLabel htmlFor="capability-test-price">{t("Probe pricing model")}</FieldLabel>
        <Select
          value={probePriceId || NONE}
          disabled={!pricingModels.data}
          onValueChange={(value) =>
            form.setValue("test_pricing_model_id", value === NONE ? "" : value, {
              shouldDirty: true,
            })
          }
        >
          <SelectTrigger
            id="capability-test-price"
            aria-invalid={Boolean(form.formState.errors.test_pricing_model_id)}
          >
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectGroup>
              <SelectItem value={NONE}>{t("None")}</SelectItem>
              {probePriceId && !pricingModels.data?.some((model) => model.id === probePriceId) && (
                <SelectItem value={probePriceId} disabled>
                  {pricingModels.isLoading
                    ? t("Loading…")
                    : `${t("Unavailable")} · ${probePriceId}`}
                </SelectItem>
              )}
              {pricingModels.data?.map((model) => (
                <SelectItem key={model.id} value={model.id}>
                  {modelLabel(model.display_name, model.source_model_id)}
                </SelectItem>
              ))}
            </SelectGroup>
          </SelectContent>
        </Select>
        {pricingModels.error && <ErrorAlert error={pricingModels.error} />}
        <FieldDescription>
          {t(
            "Set or clear both probe fields together. Scheduled tests support Responses HTTP, Chat Completions, Anthropic Messages, and Gemini generateContent.",
          )}
        </FieldDescription>
        <FieldError errors={[form.formState.errors.test_pricing_model_id]} />
      </Field>
    </>
  );
}
