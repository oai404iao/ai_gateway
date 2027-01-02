import { useReducer, useState } from "react";
import { useParams } from "react-router";
import { useReturnPath } from "@/lib/page-navigation";
import { useConfigurationDraft } from "@/hooks/use-configuration-draft";
import { z } from "zod";
import { toast } from "sonner";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Button } from "@/components/ui/button";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { Spinner } from "@/components/ui/spinner";
import { AdminDetailShell } from "@/features/admin/components/admin-detail-shell";
import { useDetailDraft, type DetailEditorProps } from "@/features/admin/use-detail-draft";
import { TransformDocumentEditor } from "@/features/admin/transforms/transform-document-editor";
import { ErrorAlert } from "@/components/shared/async-resource";
import { DetailField } from "@/components/shared/detail-field";
import { StatusBadge } from "@/components/shared/status-badge";
import {
  useConfigTemplate,
  useCreateConfigTemplate,
  useUpdateConfigTemplate,
} from "@/entities/network";
import { ApiError, controlPlaneMutationErrorMessage } from "@/api/errors";
import type { ConfigTemplateCreateInput, ConfigTemplateInput } from "@/api/types";
import { useI18n } from "@/app/i18n";

const schema = z.object({
  name: z.string().min(1, "Name is required.").max(100),
  description: z.string().nullable(),
  document: z.string(),
  enabled: z.boolean(),
});

type FormState = z.infer<typeof schema>;

const empty: FormState = {
  name: "",
  description: null,
  document: "{}",
  enabled: true,
};

export function ConfigTemplateDetailPage(props: Partial<DetailEditorProps> = {}) {
  const params = useParams();
  const id = props.id ?? params.id ?? "";
  return <ConfigTemplateDetail key={id} {...props} id={id} />;
}

function ConfigTemplateDetail({ id, embedded = false, onDone }: DetailEditorProps) {
  const isNew = id === "new";
  const returnTo = useReturnPath("/admin/transforms/templates");
  const detail = useConfigTemplate(id);
  const { data, isLoading } = detail;
  const create = useCreateConfigTemplate();
  const update = useUpdateConfigTemplate(id);
  const { t } = useI18n();
  const [state, setState] = useState<FormState>(empty);
  const [submitting, setSubmitting] = useState(false);
  const [validation, setValidation] = useState<z.ZodError | null>(null);
  const [documentValidation, setDocumentValidation] = useState<string | null>(null);
  const [documentRevision, resetDocument] = useReducer((revision: number) => revision + 1, 0);
  const draft = useConfigurationDraft(submitting);
  const editor = useDetailDraft(detail, draft.dirty, submitting, (record) => {
    setState({
      name: record.name,
      description: record.description,
      document: JSON.stringify(record.document, null, 2) ?? "{}",
      enabled: record.enabled,
    });
    setValidation(null);
    setDocumentValidation(null);
    resetDocument();
    draft.markSaved();
  });

  const patch = (partial: Partial<FormState>) => {
    draft.markDirty();
    setState((prev) => ({ ...prev, ...partial }));
  };

  const submit = async () => {
    if (editor.blocked) return;
    if (documentValidation) {
      toast.error(t(documentValidation));
      return;
    }
    let document: unknown | undefined;
    try {
      if (state.document.trim()) {
        document = JSON.parse(state.document);
      } else if (isNew) {
        document = {};
      }
    } catch {
      toast.error(t("Template document is not valid JSON."));
      return;
    }
    if (
      document !== undefined &&
      (typeof document !== "object" || document === null || Array.isArray(document))
    ) {
      toast.error(t("Template document must be a JSON object."));
      return;
    }
    const parsed = schema.safeParse(state);
    if (!parsed.success) {
      setValidation(parsed.error);
      return;
    }
    setValidation(null);
    setSubmitting(true);
    try {
      if (isNew) {
        const input: ConfigTemplateCreateInput = {
          name: parsed.data.name,
          description: parsed.data.description,
          document: document ?? {},
          enabled: parsed.data.enabled,
        };
        await create.mutateAsync(input);
        toast.success(t("Template created"));
        draft.markSaved();
        if (embedded) onDone?.();
        else draft.navigate(returnTo, { replace: true });
      } else if (editor.baseline) {
        const input: ConfigTemplateInput = {
          name: parsed.data.name,
          description: parsed.data.description,
          enabled: parsed.data.enabled,
        };
        if (document !== undefined) {
          input.document = document;
        }
        await update.mutateAsync({ input, ifMatch: editor.baseline.etag });
        draft.markSaved();
        await editor.refreshAfterSave();
        toast.success(t("Template updated"));
      }
    } catch (error) {
      if (!isNew && error instanceof ApiError && error.isConflict) {
        editor.showConflict();
      } else {
        toast.error(controlPlaneMutationErrorMessage(error, t("Save failed")));
      }
    } finally {
      setSubmitting(false);
    }
  };

  const fieldError = (path: string) => {
    const message = validation?.issues.find((issue) => issue.path.join(".") === path)?.message;
    return message ? t(message) : undefined;
  };

  return (
    <AdminDetailShell
      embedded={embedded}
      inDrawer={embedded}
      title={isNew ? t("New template") : state.name || t("Template")}
      backPath={returnTo}
      navigationGuard={draft.navigationGuard}
      isLoading={isLoading}
      error={draft.dirty ? null : editor.error}
      hasData={isNew || Boolean(editor.baseline)}
      detailCard={
        !isNew && data ? (
          <Card>
            <CardHeader>
              <CardTitle>{data.data.name}</CardTitle>
              {data.data.description && <CardDescription>{data.data.description}</CardDescription>}
            </CardHeader>
            <CardContent>
              <dl className="grid grid-cols-1 gap-4">
                <DetailField
                  label={t("Enabled")}
                  value={<StatusBadge value={data.data.enabled} />}
                />
              </dl>
            </CardContent>
          </Card>
        ) : null
      }
      editCard={
        <Card>
          <CardHeader>
            <CardTitle>{isNew ? t("Create template") : t("Edit template")}</CardTitle>
          </CardHeader>
          <CardContent>
            <form
              className="flex flex-col gap-4"
              onSubmit={(event) => {
                event.preventDefault();
                void submit();
              }}
            >
              {editor.conflict}
              {editor.error && (
                <ErrorAlert error={editor.error} onRetry={() => void detail.refetch()} />
              )}
              <FieldGroup className="grid gap-5 xl:grid-cols-2" inert={editor.pending}>
                <Field data-invalid={Boolean(fieldError("name"))}>
                  <FieldLabel htmlFor="name">{t("Name")}</FieldLabel>
                  <Input
                    id="name"
                    value={state.name}
                    onChange={(event) => patch({ name: event.target.value })}
                    aria-invalid={Boolean(fieldError("name"))}
                  />
                  {fieldError("name") ? <FieldError>{fieldError("name")}</FieldError> : null}
                </Field>
                <Field>
                  <FieldLabel htmlFor="description">{t("Description")}</FieldLabel>
                  <Input
                    id="description"
                    value={state.description ?? ""}
                    onChange={(event) => patch({ description: event.target.value || null })}
                  />
                </Field>
                <Field className="xl:col-span-2">
                  <FieldLabel>{t("Document (JSON)")}</FieldLabel>
                  <FieldDescription>{t("Constrained transform document.")}</FieldDescription>
                  <TransformDocumentEditor
                    key={documentRevision}
                    value={state.document}
                    onChange={(document) => patch({ document })}
                    onIncompleteEdit={draft.markDirty}
                    defaultApiFormat={editor.baseline?.data.api_format ?? undefined}
                    onVisualValidationChange={setDocumentValidation}
                  />
                </Field>
                <Field orientation="horizontal">
                  <FieldLabel htmlFor="template_enabled">{t("Enabled")}</FieldLabel>
                  <Switch
                    id="template_enabled"
                    checked={state.enabled}
                    onCheckedChange={(checked) => patch({ enabled: Boolean(checked) })}
                  />
                </Field>
              </FieldGroup>
              <Button type="submit" className="self-start" disabled={editor.blocked}>
                {submitting ? <Spinner data-icon="inline-start" /> : null}
                {isNew ? t("Create template") : t("Save template")}
              </Button>
            </form>
          </CardContent>
        </Card>
      }
    />
  );
}
