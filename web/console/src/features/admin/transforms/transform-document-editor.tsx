import { useEffect, useMemo, useState } from "react";
import { BookOpen, Braces, CircleAlert, FileJson2, Plus, Trash2 } from "lucide-react";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "@/components/ui/field";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/ui/select";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { Textarea } from "@/components/ui/textarea";
import { useI18n } from "@/app/i18n";
import type { ApiFormat, ApiOperation } from "@/api/types";
import { apiFormatLabel, API_FORMATS, operationApiFormat } from "@/lib/permissions";
import {
  documentVersion,
  emptyDocument,
  hasRules,
  newPatchRule,
  parseVisualDocument,
  ruleId,
  serializeDocument,
  sseEvents,
  supportsRequestJson,
  supportsStreaming,
  validateVisualDocument,
  type EditorMode,
  type TransformDocumentEditorProps,
  type VisualDocument,
} from "./transform-document-model";
import { HeaderRulesEditor, PatchRulesEditor, sectionEmpty } from "./transform-document-rules";
import { TransformDocumentReference } from "./transform-document-reference";

export function TransformDocumentEditor({
  value,
  onChange,
  onIncompleteEdit,
  operation,
  defaultApiFormat,
  preserveWhenBlank = false,
  onVisualValidationChange,
}: TransformDocumentEditorProps) {
  const { t } = useI18n();
  const fixedApiFormat = operation && operationApiFormat(operation);
  const fallbackApiFormat = fixedApiFormat ?? defaultApiFormat ?? API_FORMATS[0];
  const parsed = useMemo(
    () => parseVisualDocument(value, fallbackApiFormat, operation),
    [value, fallbackApiFormat, operation],
  );
  const [mode, setMode] = useState<EditorMode>("visual");
  const [document, setDocument] = useState<VisualDocument>(() =>
    "document" in parsed ? parsed.document : emptyDocument(fallbackApiFormat),
  );
  const [visualError, setVisualError] = useState<string | null>(
    "error" in parsed ? parsed.error : null,
  );
  const [lastEmitted, setLastEmitted] = useState<{
    value: string;
    format: ApiFormat;
    operation?: ApiOperation;
  } | null>(null);
  const [prevSynced, setPrevSynced] = useState<{
    value: string;
    format: ApiFormat;
    operation?: ApiOperation;
  }>({ value, format: fallbackApiFormat, operation });
  const [reportedError, setReportedError] = useState<string | null>(() =>
    "error" in parsed
      ? operation
        ? parsed.error
        : null
      : fixedApiFormat
        ? validateVisualDocument(parsed.document, fixedApiFormat, operation)
        : null,
  );

  if (
    prevSynced.value !== value ||
    prevSynced.format !== fallbackApiFormat ||
    prevSynced.operation !== operation
  ) {
    setPrevSynced({ value, format: fallbackApiFormat, operation });
    const matchesEmitted =
      lastEmitted?.value === value &&
      lastEmitted.format === fallbackApiFormat &&
      lastEmitted.operation === operation;
    if (!matchesEmitted) {
      setLastEmitted(null);
      if ("error" in parsed) {
        setVisualError(parsed.error);
        setReportedError(operation ? parsed.error : null);
      } else {
        setDocument({
          ...parsed.document,
          apiFormat: fixedApiFormat ?? parsed.document.apiFormat,
        });
        const error = fixedApiFormat
          ? validateVisualDocument(parsed.document, fixedApiFormat, operation)
          : null;
        setVisualError(error);
        setReportedError(error);
      }
    }
  }

  useEffect(() => {
    onVisualValidationChange?.(reportedError);
  }, [onVisualValidationChange, reportedError]);

  const apiFormat = fixedApiFormat ?? document.apiFormat;
  const allowRequestJson = supportsRequestJson(operation);
  const allowStreaming = supportsStreaming(apiFormat, operation);
  const activeDocumentVersion = documentVersion(document);
  const availableSseEvents = useMemo(
    () =>
      sseEvents(apiFormat).filter((event) => !document.sse.some((rule) => rule.event === event)),
    [apiFormat, document.sse],
  );

  const commitVisualDocument = (next: VisualDocument, writeNoop = true) => {
    setDocument(next);
    const nextApiFormat = fixedApiFormat ?? next.apiFormat;
    const error = validateVisualDocument(next, nextApiFormat, operation);
    setVisualError(error);
    setReportedError(error);
    onVisualValidationChange?.(error);
    if (error || (!writeNoop && !hasRules(next))) {
      onIncompleteEdit?.();
      return;
    }

    const nextValue = serializeDocument(next, nextApiFormat);
    setLastEmitted({ value: nextValue, format: fallbackApiFormat, operation });
    onChange(nextValue);
  };

  const applyExample = (example: Record<string, unknown>) => {
    const nextValue = JSON.stringify(example, null, 2);
    const parsed = parseVisualDocument(nextValue, fallbackApiFormat);
    if ("error" in parsed) return;
    const nextDocument = {
      ...parsed.document,
      apiFormat: fixedApiFormat ?? parsed.document.apiFormat,
    };
    setLastEmitted({ value: nextValue, format: fallbackApiFormat, operation });
    setDocument(nextDocument);
    setVisualError(null);
    setReportedError(null);
    onVisualValidationChange?.(null);
    onChange(nextValue);
    setMode("visual");
  };

  return (
    <Tabs value={mode} onValueChange={(next) => setMode(next as EditorMode)}>
      <TabsList aria-label={t("Transform editor views")}>
        <TabsTrigger value="visual">
          <Braces data-icon="inline-start" />
          {t("Visual editor")}
        </TabsTrigger>
        <TabsTrigger value="json">
          <FileJson2 data-icon="inline-start" />
          {t("JSON configuration")}
        </TabsTrigger>
        <TabsTrigger value="reference">
          <BookOpen data-icon="inline-start" />
          {t("Reference")}
        </TabsTrigger>
      </TabsList>

      {visualError && mode !== "reference" ? (
        <Alert variant="destructive">
          <CircleAlert />
          <AlertTitle>{t("Review the transform rules")}</AlertTitle>
          <AlertDescription>{t(visualError)}</AlertDescription>
        </Alert>
      ) : null}
      {"document" in parsed && (
        <TabsContent value="visual" className="flex flex-col gap-4">
          {preserveWhenBlank && !value.trim() ? (
            <Alert>
              <CircleAlert />
              <AlertTitle>{t("Stored transform is redacted")}</AlertTitle>
              <AlertDescription>
                {t(
                  "The existing document is not returned by the API. Adding or applying a visual rule replaces it; leave this editor untouched to preserve it.",
                )}
              </AlertDescription>
            </Alert>
          ) : null}

          <Card>
            <CardHeader>
              <CardTitle>{t("Transform scope")}</CardTitle>
              <CardDescription>
                {t(
                  "Templates run first, then channel overrides. Upstream authentication is applied last and cannot be changed by transform rules.",
                )}
              </CardDescription>
            </CardHeader>
            <CardContent>
              <FieldGroup className="grid gap-5 xl:grid-cols-2">
                <Field>
                  <FieldLabel>{t("Rule format")}</FieldLabel>
                  {fixedApiFormat ? (
                    <Badge variant="secondary">{apiFormatLabel(fixedApiFormat)}</Badge>
                  ) : (
                    <Select
                      value={document.apiFormat}
                      onValueChange={(next) => {
                        const nextApiFormat = next as ApiFormat;
                        if (document.sse.length > 0 && nextApiFormat !== document.apiFormat) {
                          const message =
                            "Remove streaming response rules before changing the API format.";
                          setVisualError(message);
                          onVisualValidationChange?.(message);
                          return;
                        }
                        commitVisualDocument({ ...document, apiFormat: nextApiFormat }, false);
                      }}
                    >
                      <SelectTrigger aria-label={t("Rule format")}>
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        <SelectGroup>
                          {API_FORMATS.map((format) => (
                            <SelectItem key={format} value={format}>
                              {apiFormatLabel(format)}
                            </SelectItem>
                          ))}
                        </SelectGroup>
                      </SelectContent>
                    </Select>
                  )}
                  <FieldDescription>
                    {fixedApiFormat
                      ? t("The operation fixes this transform's API format.")
                      : t("Choose the API format before adding streaming response rules.")}
                  </FieldDescription>
                </Field>
                <Field>
                  <FieldLabel>{t("Transform DSL version")}</FieldLabel>
                  <Badge variant="secondary">v{activeDocumentVersion}</Badge>
                  <FieldDescription>
                    {activeDocumentVersion === 1
                      ? t("Version 1 uses standard JSON Patch operations.")
                      : t(
                          "Version 2 adds bounded array edits, shallow object merge, target-value references, and conditions.",
                        )}
                  </FieldDescription>
                </Field>
              </FieldGroup>
            </CardContent>
          </Card>

          <div className="grid items-start gap-4 xl:grid-cols-2">
            <div className="flex flex-col gap-4">
              <HeaderRulesEditor
                rules={document.requestHeaders}
                scope="request"
                onChange={(requestHeaders) => commitVisualDocument({ ...document, requestHeaders })}
              />

              <Card>
                <CardHeader className="flex flex-row items-start justify-between gap-4">
                  <div className="flex flex-col gap-1.5">
                    <CardTitle>{t("Request body (JSON Patch)")}</CardTitle>
                    <CardDescription>
                      {allowRequestJson
                        ? t(
                            "Apply JSON Patch or version 2 array and object operations to the upstream JSON request. Model and stream remain protected.",
                          )
                        : t("This operation does not support request-body rules.")}
                    </CardDescription>
                  </div>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    disabled={!allowRequestJson}
                    onClick={() =>
                      commitVisualDocument({
                        ...document,
                        requestJson: [...document.requestJson, newPatchRule()],
                      })
                    }
                  >
                    <Plus data-icon="inline-start" />
                    {t("Add request body rule")}
                  </Button>
                </CardHeader>
                <CardContent className="flex flex-col gap-4">
                  {(allowRequestJson || document.requestJson.length > 0) && (
                    <PatchRulesEditor
                      idPrefix="request-json"
                      rules={document.requestJson}
                      scope="request"
                      onChange={(requestJson) => commitVisualDocument({ ...document, requestJson })}
                    />
                  )}
                </CardContent>
              </Card>
            </div>

            <div className="flex flex-col gap-4">
              <HeaderRulesEditor
                rules={document.responseHeaders}
                scope="response"
                onChange={(responseHeaders) =>
                  commitVisualDocument({ ...document, responseHeaders })
                }
              />

              <Card>
                <CardHeader className="flex flex-row items-start justify-between gap-4">
                  <div className="flex flex-col gap-1.5">
                    <CardTitle>{t("Response body (streaming SSE)")}</CardTitle>
                    <CardDescription>
                      {allowStreaming || !operation
                        ? t(
                            "Patch supported JSON Server-Sent Events. Non-streaming JSON response bodies always pass through unchanged.",
                          )
                        : t("This operation does not support streaming response rules.")}
                    </CardDescription>
                  </div>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    disabled={!allowStreaming || availableSseEvents.length === 0}
                    onClick={() => {
                      const event = availableSseEvents[0];
                      if (!event) return;
                      commitVisualDocument({
                        ...document,
                        sse: [...document.sse, { id: ruleId(), event, patches: [] }],
                      });
                    }}
                  >
                    <Plus data-icon="inline-start" />
                    {t("Add streaming response rule")}
                  </Button>
                </CardHeader>
                <CardContent className="flex flex-col gap-4">
                  {document.sse.length === 0
                    ? allowStreaming &&
                      sectionEmpty(
                        t("No response-body rules"),
                        t("Add a supported streaming event and JSON Patch operations."),
                      )
                    : document.sse.map((rule, index) => (
                        <Card key={rule.id}>
                          <CardHeader className="flex flex-row items-start justify-between gap-4">
                            <div className="flex flex-col gap-1.5">
                              <CardTitle>
                                {t("Streaming event rule")} {index + 1}
                              </CardTitle>
                              <CardDescription>
                                {t(
                                  "Each event can have one rule with one or more JSON Patch operations.",
                                )}
                              </CardDescription>
                            </div>
                            <Button
                              type="button"
                              variant="ghost"
                              size="sm"
                              onClick={() =>
                                commitVisualDocument({
                                  ...document,
                                  sse: document.sse.filter((_, ruleIndex) => ruleIndex !== index),
                                })
                              }
                            >
                              <Trash2 data-icon="inline-start" />
                              {t("Delete rule")}
                            </Button>
                          </CardHeader>
                          <CardContent className="flex flex-col gap-4">
                            <FieldGroup>
                              <Field>
                                <FieldLabel>{t("Event")}</FieldLabel>
                                <Select
                                  value={rule.event}
                                  onValueChange={(event) =>
                                    commitVisualDocument({
                                      ...document,
                                      sse: document.sse.map((item, ruleIndex) =>
                                        ruleIndex === index ? { ...item, event } : item,
                                      ),
                                    })
                                  }
                                >
                                  <SelectTrigger aria-label={t("Streaming response event")}>
                                    <SelectValue />
                                  </SelectTrigger>
                                  <SelectContent>
                                    <SelectGroup>
                                      {sseEvents(apiFormat).map((event) => (
                                        <SelectItem
                                          key={event}
                                          value={event}
                                          disabled={document.sse.some(
                                            (item, ruleIndex) =>
                                              ruleIndex !== index && item.event === event,
                                          )}
                                        >
                                          {event}
                                        </SelectItem>
                                      ))}
                                    </SelectGroup>
                                  </SelectContent>
                                </Select>
                              </Field>
                            </FieldGroup>
                            <PatchRulesEditor
                              idPrefix={`sse-${rule.id}`}
                              rules={rule.patches}
                              scope="sse"
                              onChange={(patches) =>
                                commitVisualDocument({
                                  ...document,
                                  sse: document.sse.map((item, ruleIndex) =>
                                    ruleIndex === index ? { ...item, patches } : item,
                                  ),
                                })
                              }
                            />
                            <Button
                              type="button"
                              variant="outline"
                              size="sm"
                              className="self-start"
                              disabled={!allowStreaming}
                              onClick={() =>
                                commitVisualDocument({
                                  ...document,
                                  sse: document.sse.map((item, ruleIndex) =>
                                    ruleIndex === index
                                      ? { ...item, patches: [...item.patches, newPatchRule()] }
                                      : item,
                                  ),
                                })
                              }
                            >
                              <Plus data-icon="inline-start" />
                              {t("Add event patch")}
                            </Button>
                          </CardContent>
                        </Card>
                      ))}
                </CardContent>
              </Card>
            </div>
          </div>

          <div className="grid gap-4 xl:grid-cols-2">
            <Alert>
              <CircleAlert />
              <AlertTitle>{t("JSON Patch note")}</AlertTitle>
              <AlertDescription>
                {t(
                  "Replace and remove require a path that already exists. Add also requires its parent path to exist.",
                )}
              </AlertDescription>
            </Alert>
            <Alert>
              <CircleAlert />
              <AlertTitle>{t("Version 2 safety boundary")}</AlertTitle>
              <AlertDescription>
                {t(
                  "Array operations target an existing array, merge is shallow and targets an existing object, and {{value}} can only read this rule's target before it runs.",
                )}
              </AlertDescription>
            </Alert>
          </div>
        </TabsContent>
      )}

      <TabsContent value="json">
        <FieldGroup>
          <Field>
            <FieldLabel htmlFor="transform-document-json">
              {t("Transform document JSON")}
            </FieldLabel>
            <FieldDescription>
              {t(
                "Use this mode for direct editing. Visual editor supports transform schema versions 1 and 2 and keeps its generated JSON synchronized.",
              )}
            </FieldDescription>
            <Textarea
              id="transform-document-json"
              rows={24}
              value={value}
              onChange={(event) => {
                setLastEmitted(null);
                onChange(event.target.value);
              }}
              className="font-mono text-xs"
              spellCheck={false}
            />
          </Field>
        </FieldGroup>
      </TabsContent>

      <TabsContent value="reference" className="flex flex-col gap-4">
        <TransformDocumentReference
          apiFormat={apiFormat}
          allowRequestJson={allowRequestJson}
          allowStreaming={allowStreaming}
          onApply={applyExample}
        />
      </TabsContent>
    </Tabs>
  );
}
