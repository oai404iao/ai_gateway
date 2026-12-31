import { parseObject, pretty } from "./samples";
import { useState } from "react";
import { useParams, useSearchParams } from "react-router";
import { ArrowUp, ArrowDown, Trash2 } from "lucide-react";
import { toast } from "sonner";
import { apiPut } from "@/api/client";
import { useI18n } from "@/app/i18n";
import { AsyncResource } from "@/components/shared/async-resource";
import { NavigationLink } from "@/components/shared/navigation-link";
import { Button } from "@/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { FieldLabel } from "@/components/ui/field";
import { Switch } from "@/components/ui/switch";
import { AdminDetailShell } from "@/features/admin/components/admin-detail-shell";
import { useConfigurationDraft } from "@/hooks/use-configuration-draft";
import { usePageOrigin, useReturnPath, withReturnTo } from "@/lib/page-navigation";
import {
  bindingPath,
  library,
  requiresPublicationCheck,
  useBindings,
  useRefreshScripts,
  useScripts,
  useTargets,
  useVersion,
  type Schema,
} from "./api";
import { Choice, Parameters, ScriptFailure } from "./fields";

export default function BindingsPage() {
  const { id = "" } = useParams();
  const query = useBindings(id);
  const scripts = useScripts();
  return (
    <AsyncResource
      isLoading={query.isLoading || scripts.isLoading}
      error={(!query.data && query.error) || (!scripts.data && scripts.error)}
    >
      {query.data && scripts.data && (
        <BindingEditor key={id} id={id} initial={query.data} scripts={scripts.data} />
      )}
    </AsyncResource>
  );
}

function BindingParameters({
  script,
  raw,
  onChange,
}: {
  script: Schema["ScriptSummary"];
  raw: string;
  onChange: (v: string) => void;
}) {
  const version = useVersion(script.id, script.active_version);
  return (
    <>
      <ScriptFailure error={version.error} />
      <Parameters schema={version.data?.config_schema} raw={raw} onChange={onChange} />
    </>
  );
}

function BindingEditor({
  id,
  initial,
  scripts,
}: {
  id: string;
  initial: { data: Schema["CapabilityScripts"]; etag: string };
  scripts: Schema["ScriptSummary"][];
}) {
  const { t } = useI18n();
  const [params] = useSearchParams();
  const { labels } = useTargets();
  const origin = usePageOrigin();
  const back = useReturnPath(library);
  const refresh = useRefreshScripts();
  const active = scripts.filter((s) => s.active_version !== null);
  const [selected, setSelected] = useState(params.get("script") ?? active[0]?.id ?? "");
  const [rows, setRows] = useState(() =>
    initial.data.bindings.map((b) => ({ ...b, config: pretty(b.config) })),
  );
  const [etag, setETag] = useState(initial.etag);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<unknown>();
  const draft = useConfigurationDraft(saving);
  function change(next: typeof rows) {
    setRows(next);
    draft.markDirty();
  }
  function move(i: number, step: number) {
    const next = [...rows];
    [next[i], next[i + step]] = [next[i + step], next[i]];
    change(next);
  }
  async function save() {
    setSaving(true);
    setError(null);
    try {
      const payload = {
        bindings: rows.map((row) => ({ ...row, config: parseObject(row.config) })),
      };
      await apiPut(bindingPath(id), payload, etag);
      draft.markSaved();
      toast.success(t("Bindings applied"));
      await refresh();
      draft.navigate(back);
    } catch (e) {
      setError(e);
      if (requiresPublicationCheck(e)) {
        setETag("");
        await refresh();
      }
    } finally {
      setSaving(false);
    }
  }
  return (
    <AdminDetailShell
      title={t("Manage bindings")}
      description={labels.get(id) ?? id}
      backPath={back}
      isLoading={false}
      error={null}
      hasData
      navigationGuard={draft.navigationGuard}
      headerActions={
        <NavigationLink to={withReturnTo(`${library}/new?capability=${id}`, origin)}>
          {t("New script")}
        </NavigationLink>
      }
      editCard={
        <div className="flex min-w-0 flex-col gap-4" inert={saving}>
          {rows.map((row, i) => {
            const script = scripts.find((s) => s.id === row.script_id);
            const patch = (partial: Partial<typeof row>) =>
              change(rows.map((r, j) => (i === j ? { ...r, ...partial } : r)));
            return (
              <Card key={`${row.script_id}:${i}`}>
                <CardHeader>
                  <CardTitle className="flex flex-wrap items-center gap-2">
                    <NavigationLink
                      variant="link"
                      to={withReturnTo(
                        `${library}/${row.script_id}?capability=${id}&position=${i}`,
                        origin,
                      )}
                    >
                      #{i + 1} {script?.name ?? row.script_id}
                    </NavigationLink>
                    <span>
                      {script?.active_version ? `v${script.active_version}` : t("Inactive")}
                    </span>
                    <FieldLabel>
                      <Switch
                        checked={row.enabled}
                        onCheckedChange={(enabled) => patch({ enabled })}
                      />
                      {t("Enabled")}
                    </FieldLabel>
                    <Button
                      variant="outline"
                      size="icon-sm"
                      aria-label={t("Move up")}
                      disabled={!i}
                      onClick={() => move(i, -1)}
                    >
                      <ArrowUp />
                    </Button>
                    <Button
                      variant="outline"
                      size="icon-sm"
                      aria-label={t("Move down")}
                      disabled={i === rows.length - 1}
                      onClick={() => move(i, 1)}
                    >
                      <ArrowDown />
                    </Button>
                    <Button
                      variant="outline"
                      size="icon-sm"
                      aria-label={t("Unbind")}
                      onClick={() => change(rows.filter((_, j) => j !== i))}
                    >
                      <Trash2 />
                    </Button>
                  </CardTitle>
                </CardHeader>
                <CardContent>
                  {script && (
                    <BindingParameters
                      script={script}
                      raw={row.config}
                      onChange={(config) => patch({ config })}
                    />
                  )}
                </CardContent>
              </Card>
            );
          })}
          {active.length ? (
            <div className="flex items-end gap-3">
              <Choice
                label={t("Active script")}
                value={selected}
                choices={active.map((s) => [s.id, `${s.name} · v${s.active_version}`])}
                onChange={setSelected}
              />
              <Button
                variant="outline"
                disabled={!active.some((s) => s.id === selected)}
                onClick={() =>
                  change([...rows, { script_id: selected, enabled: true, config: "{}" }])
                }
              >
                {t("Append script")}
              </Button>
            </div>
          ) : (
            <p>{t("Publish a script before binding it.")}</p>
          )}
          <ScriptFailure error={error} />
          <Button className="self-start" disabled={!draft.dirty || saving || !etag} onClick={save}>
            {t("Apply bindings")}
          </Button>
        </div>
      }
    />
  );
}
