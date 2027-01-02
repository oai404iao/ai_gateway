import { useState, type FormEvent } from "react";
import { ArrowDownIcon, ArrowUpIcon, PlusIcon, Trash2Icon } from "lucide-react";
import { useI18n } from "@/app/i18n";
import type { SystemSessionAffinityKeySource, SystemSessionAffinityRule } from "@/api/types";
import { Alert, AlertDescription, AlertTitle } from "@/components/ui/alert";
import { Button } from "@/components/ui/button";
import {
  DialogClose,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/ui/dialog";
import {
  Field,
  FieldContent,
  FieldDescription,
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
import { Switch } from "@/components/ui/switch";
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group";
import { StringListField } from "@/components/shared/string-list-field";
import {
  EMPTY_RULE,
  moveItem,
  sourceValue,
  sourceWithValue,
  validateRule,
} from "./session-affinity-rules";

export function AffinityRuleEditor({
  rules,
  editingIndex,
  onSave,
}: {
  rules: SystemSessionAffinityRule[];
  editingIndex: number | null;
  onSave: (rules: SystemSessionAffinityRule[]) => void;
}) {
  const { t } = useI18n();
  const [draft, setDraft] = useState(editingIndex === null ? EMPTY_RULE : rules[editingIndex]);
  const [editorError, setEditorError] = useState<string | null>(null);
  const saveRule = (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    event.stopPropagation();
    const normalized = {
      ...draft,
      name: draft.name.trim(),
      model_regex: draft.model_regex.map((pattern) => pattern.trim()).filter(Boolean),
      key_sources: draft.key_sources.map((source) =>
        sourceWithValue(source.type, sourceValue(source).trim()),
      ),
      value_regex: draft.value_regex?.trim() || null,
    };
    const error = validateRule(normalized, rules, editingIndex);
    if (error) {
      setEditorError(error);
      return;
    }
    const next = [...rules];
    next[editingIndex ?? next.length] = normalized;
    onSave(next);
  };

  const addSource = () =>
    setDraft((current) => ({
      ...current,
      key_sources: [...current.key_sources, { type: "request_header", name: "" }],
    }));

  return (
    <DialogContent className="max-h-[calc(100vh-2rem)] overflow-y-auto sm:max-w-3xl">
      <form onSubmit={saveRule}>
        <DialogHeader>
          <DialogTitle>
            {t(editingIndex === null ? "Add affinity rule" : "Edit affinity rule")}
          </DialogTitle>
          <DialogDescription>
            {t(
              "A rule extracts one bounded scalar key and scopes it automatically by API key and model rule.",
            )}
          </DialogDescription>
        </DialogHeader>

        <FieldGroup className="grid gap-5 py-4 md:grid-cols-2">
          {editorError ? (
            <Alert className="md:col-span-2" variant="destructive">
              <AlertTitle>{t("Review the rule")}</AlertTitle>
              <AlertDescription>{t(editorError)}</AlertDescription>
            </Alert>
          ) : null}

          <Field>
            <FieldLabel htmlFor="affinity_rule_name">{t("Rule name")}</FieldLabel>
            <Input
              id="affinity_rule_name"
              value={draft.name}
              maxLength={64}
              onChange={(event) =>
                setDraft((current) => ({ ...current, name: event.target.value }))
              }
            />
          </Field>

          <Field orientation="horizontal">
            <FieldContent>
              <FieldLabel htmlFor="affinity_rule_enabled">{t("Enable rule")}</FieldLabel>
            </FieldContent>
            <Switch
              id="affinity_rule_enabled"
              checked={draft.enabled}
              onCheckedChange={(checked) =>
                setDraft((current) => ({ ...current, enabled: Boolean(checked) }))
              }
            />
          </Field>

          <FieldSet className="min-w-0 md:col-span-2">
            <FieldLegend variant="label">{t("API formats")}</FieldLegend>
            <ToggleGroup
              className="flex-wrap"
              multiple
              variant="outline"
              value={draft.api_formats}
              onValueChange={(formats) =>
                setDraft((current) => ({
                  ...current,
                  api_formats: formats as SystemSessionAffinityRule["api_formats"],
                }))
              }
            >
              <ToggleGroupItem value="open_ai_chat_completions">
                {t("Chat Completions")}
              </ToggleGroupItem>
              <ToggleGroupItem value="open_ai_responses">{t("Responses")}</ToggleGroupItem>
              <ToggleGroupItem value="anthropic_messages">Anthropic Messages</ToggleGroupItem>
              <ToggleGroupItem value="gemini_generate_content">
                Gemini GenerateContent
              </ToggleGroupItem>
            </ToggleGroup>
          </FieldSet>

          <StringListField
            id="affinity_model_regex"
            variant="tokens"
            label={t("Model regular expressions")}
            value={draft.model_regex}
            onChange={(model_regex) => setDraft((current) => ({ ...current, model_regex }))}
            placeholder="^gpt-.*$"
            description={t("Leave empty to match every model in the selected formats.")}
          />

          <Field>
            <FieldLabel htmlFor="affinity_value_regex">{t("Value regular expression")}</FieldLabel>
            <Input
              id="affinity_value_regex"
              value={draft.value_regex ?? ""}
              placeholder={t("Optional")}
              onChange={(event) =>
                setDraft((current) => ({
                  ...current,
                  value_regex: event.target.value || null,
                }))
              }
            />
            <FieldDescription>
              {t("Optional filter applied after a key source extracts a value.")}
            </FieldDescription>
          </Field>

          <Field>
            <FieldLabel htmlFor="affinity_rule_ttl">{t("Rule TTL (seconds)")}</FieldLabel>
            <Input
              id="affinity_rule_ttl"
              type="number"
              min={1}
              max={604_800}
              value={draft.ttl_seconds ?? ""}
              placeholder={t("Use default")}
              onChange={(event) =>
                setDraft((current) => ({
                  ...current,
                  ttl_seconds: event.target.value === "" ? null : event.target.valueAsNumber,
                }))
              }
            />
          </Field>

          <FieldSet className="md:col-span-2">
            <FieldLegend variant="label">{t("Key sources")}</FieldLegend>
            <FieldDescription>
              {t("Sources are tried in order until one yields a non-empty scalar value.")}
            </FieldDescription>
            <FieldGroup>
              {draft.key_sources.map((source, index) => (
                <Field key={`${source.type}-${index}`} orientation="responsive">
                  <Select
                    value={source.type}
                    onValueChange={(type) =>
                      setDraft((current) => ({
                        ...current,
                        key_sources: current.key_sources.map((candidate, sourceIndex) =>
                          sourceIndex === index
                            ? sourceWithValue(type as SystemSessionAffinityKeySource["type"], "")
                            : candidate,
                        ),
                      }))
                    }
                  >
                    <SelectTrigger className="w-40">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      <SelectGroup>
                        <SelectItem value="request_header">{t("Request header")}</SelectItem>
                        <SelectItem value="json_pointer">{t("JSON pointer")}</SelectItem>
                      </SelectGroup>
                    </SelectContent>
                  </Select>
                  <Input
                    aria-label={t("Key source value")}
                    value={sourceValue(source)}
                    placeholder={
                      source.type === "request_header" ? "session_id" : "/prompt_cache_key"
                    }
                    onChange={(event) =>
                      setDraft((current) => ({
                        ...current,
                        key_sources: current.key_sources.map((candidate, sourceIndex) =>
                          sourceIndex === index
                            ? sourceWithValue(source.type, event.target.value)
                            : candidate,
                        ),
                      }))
                    }
                  />
                  <div className="flex gap-1">
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon-sm"
                      aria-label={t("Move source up")}
                      disabled={index === 0}
                      onClick={() =>
                        setDraft((current) => ({
                          ...current,
                          key_sources: moveItem(current.key_sources, index, -1),
                        }))
                      }
                    >
                      <ArrowUpIcon />
                    </Button>
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon-sm"
                      aria-label={t("Move source down")}
                      disabled={index === draft.key_sources.length - 1}
                      onClick={() =>
                        setDraft((current) => ({
                          ...current,
                          key_sources: moveItem(current.key_sources, index, 1),
                        }))
                      }
                    >
                      <ArrowDownIcon />
                    </Button>
                    <Button
                      type="button"
                      variant="ghost"
                      size="icon-sm"
                      aria-label={t("Delete source")}
                      onClick={() =>
                        setDraft((current) => ({
                          ...current,
                          key_sources: current.key_sources.filter(
                            (_, sourceIndex) => sourceIndex !== index,
                          ),
                        }))
                      }
                    >
                      <Trash2Icon />
                    </Button>
                  </div>
                </Field>
              ))}
              <Button
                type="button"
                variant="outline"
                className="self-start"
                disabled={draft.key_sources.length >= 8}
                onClick={addSource}
              >
                <PlusIcon data-icon="inline-start" />
                {t("Add key source")}
              </Button>
            </FieldGroup>
          </FieldSet>
        </FieldGroup>

        <DialogFooter>
          <DialogClose render={<Button type="button" variant="outline" />}>
            {t("Cancel")}
          </DialogClose>
          <Button type="submit">{t("Save rule")}</Button>
        </DialogFooter>
      </form>
    </DialogContent>
  );
}
