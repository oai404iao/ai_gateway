import { useState } from "react";
import { FormProvider, useForm } from "react-hook-form";
import { zodResolver } from "@hookform/resolvers/zod";
import { toast } from "sonner";
import { Button } from "@/components/ui/button";
import { Sheet, SheetContent, SheetFooter, SheetHeader, SheetTitle } from "@/components/ui/sheet";
import { FieldGroup } from "@/components/ui/field";
import { Spinner } from "@/components/ui/spinner";
import { ApiError } from "@/api/errors";
import { useI18n } from "@/app/i18n";
import { dateTimeLocalToIso } from "@/lib/dates";
import { ApiKeyFields } from "./api-key-fields";
import { createSchema, emptyKeyValues, type CreateValues } from "./api-key-schema";
import { useCreateOwnApiKey, type useOwnApiKeyOptions } from "./api";

function createErrorMessage(error: unknown, t: (key: string) => string): string {
  if (error instanceof ApiError) {
    switch (error.code) {
      case "default_api_key_policy_required":
        return t(
          "Create an API key policy, then assign it to this user under Administration → Users.",
        );
      case "default_api_key_policy_disabled":
        return t(
          "Your default API key policy is disabled. Ask an administrator to enable or replace it.",
        );
      case "api_key_target_not_allowed":
        return t("One or more selected targets are no longer allowed by your API key policy.");
      default:
        return error.message;
    }
  }
  return error instanceof Error ? error.message : t("Create failed");
}

export function CreateApiKeySheet({
  open,
  onOpenChange,
  options,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  options: ReturnType<typeof useOwnApiKeyOptions>;
}) {
  const create = useCreateOwnApiKey();
  const { t } = useI18n();
  const [submitting, setSubmitting] = useState(false);
  const form = useForm<CreateValues>({
    resolver: zodResolver(createSchema),
    defaultValues: emptyKeyValues,
  });
  const onSubmit = async (values: CreateValues) => {
    setSubmitting(true);
    try {
      await create.mutateAsync({
        ...values,
        expires_at: dateTimeLocalToIso(values.expires_at),
      });
      onOpenChange(false);
      form.reset();
      toast.success(t("API key created"));
    } catch (error) {
      toast.error(createErrorMessage(error, t));
    } finally {
      setSubmitting(false);
    }
  };
  return (
    <Sheet
      open={open}
      onOpenChange={(next) => {
        if (submitting) return;
        onOpenChange(next);
        if (!next) form.reset();
      }}
    >
      <SheetContent className="overflow-y-auto data-[side=right]:w-full data-[side=right]:sm:max-w-2xl">
        <SheetHeader className="border-b pr-12">
          <SheetTitle>{t("New API key")}</SheetTitle>
        </SheetHeader>
        <form onSubmit={form.handleSubmit(onSubmit)} className="flex flex-col gap-4 px-4">
          <FormProvider {...form}>
            <FieldGroup className="grid gap-5 md:grid-cols-2">
              <ApiKeyFields
                groups={options.data?.groups ?? []}
                channels={options.data?.channels ?? []}
                policyEnabled={options.data?.policy_enabled}
                optionsError={options.error ? createErrorMessage(options.error, t) : undefined}
              />
            </FieldGroup>
          </FormProvider>
          <SheetFooter className="sticky bottom-0 flex-row justify-end border-t bg-background px-0">
            <Button
              type="submit"
              disabled={submitting || options.isLoading || Boolean(options.error)}
            >
              {submitting || options.isLoading ? <Spinner data-icon="inline-start" /> : null}
              {t("Create key")}
            </Button>
          </SheetFooter>
        </form>
      </SheetContent>
    </Sheet>
  );
}
