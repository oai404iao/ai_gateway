import { pretty } from "./samples";
import { useEffect, useEffectEvent, useRef, useState } from "react";
import { useMutation, useQuery } from "@tanstack/react-query";
import { useParams, useSearchParams } from "react-router";
import { toast } from "sonner";
import { apiGet, apiGetDetail, apiSend, buildQuery } from "@/api/client";
import { useI18n } from "@/app/i18n";
import { AsyncResource } from "@/components/shared/async-resource";
import { ConfirmDialog } from "@/components/shared/confirm-dialog";
import { NavigationLink } from "@/components/shared/navigation-link";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Field, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { AdminDetailShell } from "@/features/admin/components/admin-detail-shell";
import { useConfigurationDraft } from "@/hooks/use-configuration-draft";
import { usePageOrigin, useReturnPath, withReturnTo } from "@/lib/page-navigation";
import { cn } from "@/lib/utils";
import {
  library,
  scripts,
  requiresPublicationCheck,
  useRefreshScripts,
  useTargets,
  useVersion,
  type Schema,
} from "./api";
import { CodeEditor, defaultScript, type EditorHandle } from "./code-editor";
import { Choice, ScriptFailure } from "./fields";
import { PreviewPanel } from "./preview-panel";
import { Difference, Versions } from "./versions";

type Snapshot = { data: Schema["ScriptDetail"]; etag: string };
type Action = "save" | "publish" | "disable" | Schema["ScriptVersion"];
const read = (id: string, signal?: AbortSignal) =>
  apiGetDetail<Schema["ScriptDetail"]>(`${scripts}/${id}`, signal);

export default function ScriptPage() {
  const { id = "" } = useParams();
  const isNew = id === "new";
  const [createdId, setCreatedId] = useState<string>();
  const sameEditor = isNew || id === createdId;
  const query = useQuery({
    queryKey: ["script-editor", id],
    enabled: !isNew,
    queryFn: ({ signal }) => read(id, signal),
    gcTime: 0,
    staleTime: Infinity,
  });
  return (
    <AsyncResource isLoading={!sameEditor && query.isLoading} error={!query.data && query.error}>
      {(sameEditor || query.data) && (
        <Workspace
          key={sameEditor ? "new" : id}
          initial={query.data}
          loading={query.isLoading}
          onCreated={setCreatedId}
        />
      )}
    </AsyncResource>
  );
}

function Workspace({
  initial,
  loading,
  onCreated,
}: {
  initial?: Snapshot;
  loading: boolean;
  onCreated: (id: string) => void;
}) {
  const { t } = useI18n();
  const [params] = useSearchParams();
  const origin = usePageOrigin();
  const back = useReturnPath(library);
  const [updated, setSnapshot] = useState<Snapshot>();
  const snapshot = updated ?? initial;
  const script = snapshot?.data;
  const [name, setName] = useState(script?.name ?? "");
  const [source, setSource] = useState(script?.source ?? defaultScript);
  const [action, setAction] = useState<Exclude<Action, "save">>();
  const [writing, setBusy] = useState(false);
  const busy = loading || writing;
  const preflight = useMutation({
    mutationFn: (review: Snapshot) =>
      apiSend<Schema["ScriptPreflight"]>(
        `${scripts}/${review.data.id}/versions?dry_run=true`,
        "POST",
        {},
        { ifMatch: review.etag },
      ),
  });
  const [error, setError] = useState<unknown>();
  const [pending, setPending] = useState(false);
  const [pane, setPane] = useState("edit");
  const [tab, setTab] = useState("code");
  const { labels, targets, error: targetError } = useTargets();
  const [capability, setCapability] = useState(
    params.get("capability") ?? script?.bindings[0]?.capability_id,
  );
  const target = targets.find((c) => c.id === capability) ?? targets[0];
  const refresh = useRefreshScripts();
  const active = useVersion(script?.id ?? "", script?.active_version);
  const dirty = name !== (script?.name ?? "") || source !== (script?.source ?? defaultScript);
  const draft = useConfigurationDraft(busy, dirty);
  const run = useRef<HTMLButtonElement>(null);
  const editor = useRef<EditorHandle>(null);
  const save = useRef<HTMLButtonElement>(null);
  const keyPress = useEffectEvent((e: KeyboardEvent) => {
    if (!(e.metaKey || e.ctrlKey) || e.isComposing || action || busy) return;
    if (e.key.toLowerCase() === "s") {
      e.preventDefault();
      e.stopPropagation();
      save.current?.click();
    }
    if (e.key === "Enter") {
      e.preventDefault();
      e.stopPropagation();
      setPane("preview");
      run.current?.click();
    }
  });
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => keyPress(e);
    window.addEventListener("keydown", onKey, true);
    return () => window.removeEventListener("keydown", onKey, true);
  }, []);
  function jump(line: number, column: number) {
    setPane("edit");
    setTab("code");
    requestAnimationFrame(() => editor.current?.jump(line, column));
  }
  const runtime = useQuery({
    queryKey: ["console", "system", "load"],
    enabled: !!script,
    queryFn: ({ signal }) => apiGet<Schema["SystemLoadReport"]>("/system/load", signal),
    staleTime: 0,
  });
  const status = runtime.data?.configuration;
  const applied =
    !pending &&
    status?.available &&
    !status.unknown &&
    !status.changing &&
    status.revision === status.applied;
  async function write(command: Action) {
    if (busy) return;
    setBusy(true);
    setError(null);
    setAction(undefined);
    const path = script ? `${scripts}/${script.id}` : scripts;
    const options = { ifMatch: snapshot?.etag };
    try {
      if (command === "save") {
        const input: Schema["ScriptInput"] = { name: name.trim(), source, sdk_version: 1 };
        const result = await apiSend<Schema["MutationResponse"]>(
          path,
          script ? "PUT" : "POST",
          input,
          options,
        );
        toast.success(t("Draft saved"));
        setName(input.name);
        if (!script) {
          onCreated(result.id);
          draft.markSaved();
          void refresh(true);
          draft.navigate(
            withReturnTo(`${library}/${result.id}${buildQuery({ capability: target?.id })}`, back),
            { replace: true },
          );
          return;
        }
      } else if (command === "publish") await apiSend(`${path}/versions`, "POST", {}, options);
      else
        await apiSend(
          `${path}/active-version`,
          "PUT",
          { version: command === "disable" ? null : command.version },
          options,
        );
      if (script) {
        setSnapshot(await read(script.id));
        await refresh(command === "save");
        if (command !== "save") setPending(false);
      }
      if (command !== "save") toast.success(t("Applied"));
    } catch (e) {
      setError(e);
      if (script && requiresPublicationCheck(e)) {
        setPending(true);
        await Promise.allSettled([refresh(), read(script.id).then(setSnapshot)]);
      }
    } finally {
      setBusy(false);
    }
  }
  const confirmTitle =
    action === "publish"
      ? t("Publish draft")
      : action === "disable"
        ? t("Disable globally")
        : t("Activate v{version}", { version: action?.version ?? 0 });
  const locations = script?.bindings.map((b) => (
    <div
      className="flex flex-col gap-1 border-b py-2 text-sm"
      key={`${b.capability_id}-${b.position}`}
    >
      <NavigationLink
        className="h-auto justify-start whitespace-normal"
        variant="link"
        to={withReturnTo(`${library}/bindings/${b.capability_id}?script=${script.id}`, origin)}
      >
        #{b.position + 1} · {labels.get(b.capability_id) ?? b.capability_id} ·{" "}
        {b.enabled ? t("Enabled") : t("Disabled")}
      </NavigationLink>
      <code className="break-all">{JSON.stringify(b.config)}</code>
    </div>
  ));
  return (
    <AdminDetailShell
      title={script?.name ?? t("New script")}
      backPath={back}
      error={null}
      isLoading={false}
      hasData
      navigationGuard={draft.navigationGuard}
      headerActions={
        <>
          {script?.active_version && (
            <Button variant="outline" disabled={busy} onClick={() => setAction("disable")}>
              {t("Disable globally")}
            </Button>
          )}
          <Button
            ref={save}
            variant="outline"
            disabled={!name.trim() || busy || (!dirty && !!script)}
            onClick={() => write("save")}
          >
            {t("Save draft")}
          </Button>
          <Button
            disabled={busy || dirty || !script || pending || !script.has_draft_changes}
            onClick={() => {
              if (!snapshot) return;
              setError(null);
              setAction("publish");
              preflight.mutate(snapshot);
            }}
          >
            {t("Publish draft")}
          </Button>
        </>
      }
      editCard={
        <div className="flex min-w-0 flex-col gap-4" inert={busy}>
          <div className="flex flex-wrap items-center gap-2">
            <Badge variant="secondary">
              {dirty ? t("Unsaved changes") : script ? t("Draft saved") : t("Draft")}
            </Badge>
            {script?.has_draft_changes && (
              <Badge variant="outline">{t("Unpublished changes")}</Badge>
            )}
            {script && (
              <Badge variant={applied ? "success" : "secondary"}>
                {script.active_version
                  ? `${t(applied ? "Active version" : "Saved version")} v${script.active_version}`
                  : t("Inactive")}
              </Badge>
            )}
            {script && status && !applied && (
              <span role="status" className="text-sm">
                {t("Committed but not applied. Reload after fixing the configuration.")}
              </span>
            )}
          </div>
          <ScriptFailure error={error} jump={jump} />
          <div className="lg:hidden">
            <Tabs value={pane} onValueChange={(v) => setPane(String(v))}>
              <TabsList>
                <TabsTrigger value="edit">{t("Edit")}</TabsTrigger>
                <TabsTrigger value="preview">{t("Offline preview")}</TabsTrigger>
              </TabsList>
            </Tabs>
          </div>
          <div className="grid min-w-0 items-start gap-4 lg:grid-cols-2">
            <Card className={cn("min-w-0", pane !== "edit" && "hidden lg:flex")}>
              <CardHeader>
                <Field>
                  <FieldLabel htmlFor="script-name">{t("Script name")}</FieldLabel>
                  <Input id="script-name" value={name} onChange={(e) => setName(e.target.value)} />
                </Field>
              </CardHeader>
              <CardContent>
                <Tabs value={tab} onValueChange={(v) => setTab(String(v))}>
                  <TabsList>
                    <TabsTrigger value="code">{t("Code")}</TabsTrigger>
                    <TabsTrigger value="bindings">
                      {t("Bindings")} {script?.reference_count ?? 0}
                    </TabsTrigger>
                    <TabsTrigger value="versions">{t("Versions")}</TabsTrigger>
                  </TabsList>
                  <TabsContent value="code" keepMounted>
                    <CodeEditor ref={editor} source={source} onChange={setSource} />
                  </TabsContent>
                  <TabsContent value="bindings">
                    {locations?.length ? (
                      locations
                    ) : (
                      <p>{t("No bindings. Publishing will not affect traffic.")}</p>
                    )}
                    {script?.active_version && target && (
                      <NavigationLink
                        className="mt-3"
                        to={withReturnTo(
                          `${library}/bindings/${target.id}?script=${script.id}`,
                          origin,
                        )}
                      >
                        {t("Manage bindings")}
                      </NavigationLink>
                    )}
                  </TabsContent>
                  <TabsContent value="versions">
                    {script ? (
                      <Versions script={script} active={active.data} onActivate={setAction} />
                    ) : (
                      t("No published versions")
                    )}
                  </TabsContent>
                </Tabs>
              </CardContent>
            </Card>
            <Card className={cn("min-w-0", pane !== "preview" && "hidden lg:flex")}>
              <CardHeader>
                <CardTitle>{t("Offline preview")}</CardTitle>
              </CardHeader>
              <CardContent className="flex min-w-0 flex-col gap-3">
                <ScriptFailure error={targetError} />
                {target ? (
                  <>
                    <Choice
                      label={t("Target capability")}
                      value={target.id}
                      choices={Array.from(labels)}
                      onChange={setCapability}
                    />
                    <PreviewPanel
                      key={target.id}
                      source={source}
                      script={script}
                      target={target}
                      schema={
                        source === active.data?.source ? active.data.config_schema : undefined
                      }
                      position={params.has("position") ? Number(params.get("position")) : undefined}
                      runRef={run}
                      jump={jump}
                    />
                  </>
                ) : (
                  <p>{t("Configure a generation capability to run a sample.")}</p>
                )}
              </CardContent>
            </Card>
          </div>
          {action && script && (
            <ConfirmDialog
              open
              title={confirmTitle}
              onOpenChange={(open) => {
                if (!open) setAction(undefined);
              }}
              onConfirm={() => write(action)}
              confirmLabel={confirmTitle}
              destructive={action === "disable"}
              confirmDisabled={
                busy ||
                (action === "publish" && !preflight.data?.valid) ||
                (action !== "disable" && !!script.active_version && !active.data)
              }
              description={
                locations?.length
                  ? t("Affected bindings: {count}", { count: locations.length })
                  : t("No bindings. Publishing will not affect traffic.")
              }
              content={
                <div className="max-h-[55vh] min-w-0 overflow-auto">
                  {action === "publish" && (
                    <>
                      {preflight.isPending && (
                        <p role="status">{t("Checking draft and bindings…")}</p>
                      )}
                      <ScriptFailure
                        error={preflight.error}
                        jump={(line, column) => {
                          setAction(undefined);
                          jump(line, column);
                        }}
                      />
                    </>
                  )}
                  {locations}
                  {action !== "disable" && (
                    <>
                      <ScriptFailure error={active.error} />
                      <Difference
                        before={active.data?.source ?? ""}
                        after={action === "publish" ? script.source : action.source}
                      />
                    </>
                  )}
                  {typeof action === "object" && (
                    <pre className="text-xs">{pretty(action.config_schema)}</pre>
                  )}
                </div>
              }
            />
          )}
        </div>
      }
    />
  );
}
