import { useProviders } from "@/features/admin/providers/api";
import { useMemo, useRef, useState } from "react";
import { useLocation, useNavigate } from "react-router";
import { Combobox } from "@base-ui/react/combobox";
import {
  Boxes,
  CornerDownLeft,
  KeyRound,
  Languages,
  Layers,
  ListTree,
  Monitor,
  Moon,
  Network,
  Plus,
  RefreshCw,
  Route,
  Search,
  Sparkles,
  Sun,
  UserRound,
  type LucideIcon,
} from "lucide-react";
import { toast } from "sonner";
import type { ConsoleSearchItem } from "@/api/types";
import { useI18n } from "@/app/i18n";
import { useTheme } from "@/app/theme";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Dialog, DialogClose, DialogContent, DialogTitle } from "@/components/ui/dialog";
import { Input } from "@/components/ui/input";
import { Spinner } from "@/components/ui/spinner";
import { useConsoleSearch } from "@/entities/search";
import { useReload } from "@/entities/system";
import { useDebouncedValue } from "@/hooks/use-debounced-value";
import { finderPages } from "./nav";

const UUID_PATTERN = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

const ENTITY_KIND_META: Record<ConsoleSearchItem["kind"], { icon: LucideIcon; label: string }> = {
  model: { icon: Route, label: "Model" },
  logical_channel: { icon: Boxes, label: "Logical channel" },
  routing_group: { icon: Layers, label: "Routing group" },
  upstream_access: { icon: Network, label: "Upstream access" },
  upstream_credential: { icon: KeyRound, label: "Upstream credential" },
  user: { icon: UserRound, label: "User" },
};

interface PaletteItem {
  id: string;
  category: "direct" | "entity" | "page" | "action";
  title: string;
  subtitle?: string;
  badge?: string;
  icon: LucideIcon;
  navigateTo?: string;
  onSelect?: () => void;
}

interface PaletteGroup {
  value: "direct" | "entity" | "page" | "action";
  label: string;
  items: PaletteItem[];
}

function matchesQuery(fields: (string | undefined)[], normalizedQuery: string): boolean {
  if (!normalizedQuery) return true;
  return fields.some((value) => value?.toLocaleLowerCase().includes(normalizedQuery));
}

export function PageFinder({
  admin,
  open,
  onOpenChange,
}: {
  admin: boolean;
  open: boolean;
  onOpenChange: (open: boolean) => void;
}) {
  const { locale, setLocale, t } = useI18n();
  const { theme, setTheme } = useTheme();
  const { pathname, search: locationSearch } = useLocation();
  const navigate = useNavigate();
  const reload = useReload();
  const input = useRef<HTMLInputElement>(null);
  const navigating = useRef(false);
  const [query, setQuery] = useState("");

  const debouncedQuery = useDebouncedValue(query, 180);
  const providers = useProviders(open && admin);
  const search = useConsoleSearch(debouncedQuery, { enabled: open && admin });

  const trimmedQuery = query.trim();
  const normalizedQuery = trimmedQuery.toLocaleLowerCase();
  const isUuid = UUID_PATTERN.test(trimmedQuery);
  const isSearchingEntities = admin && trimmedQuery.length > 0 && search.isFetching;

  const handleOpenChange = (nextOpen: boolean) => {
    if (!nextOpen) setQuery("");
    onOpenChange(nextOpen);
  };

  const groups = useMemo<PaletteGroup[]>(() => {
    const nextGroups: PaletteGroup[] = [];

    if (isUuid) {
      const target = `${admin ? "/admin/request-logs" : "/usage/request-logs"}?id=${trimmedQuery}`;
      nextGroups.push({
        value: "direct",
        label: t("Direct jump"),
        items: [
          {
            id: `direct:${trimmedQuery}`,
            category: "direct",
            title: t("Open request log"),
            subtitle: trimmedQuery,
            icon: ListTree,
            navigateTo: target,
          },
        ],
      });
    }

    if (admin && trimmedQuery.length > 0 && (search.data?.items.length ?? 0) > 0) {
      const entityItems: PaletteItem[] = (search.data?.items ?? []).map((entity) => {
        const meta = ENTITY_KIND_META[entity.kind];
        return {
          id: `entity:${entity.kind}:${entity.id}`,
          category: "entity",
          title: entity.title,
          subtitle: entity.subtitle,
          badge: t(meta.label),
          icon: meta.icon,
          navigateTo: entity.href,
        };
      });
      nextGroups.push({
        value: "entity",
        label: t("Matching entities"),
        items: entityItems,
      });
    }

    const pageItems: PaletteItem[] = finderPages(
      admin,
      providers.data,
      pathname.startsWith("/admin/"),
    )
      .map(({ item, parents }) => ({
        item,
        group: parents.map((label) => t(label)).join(" / "),
        text: t(item.label),
      }))
      .filter(({ item, group, text }) =>
        matchesQuery([text, group, item.label, item.path], normalizedQuery),
      )
      .map(({ item, group, text }) => ({
        id: `page:${item.path}`,
        category: "page",
        title: text,
        subtitle: group,
        icon: item.icon,
        navigateTo: item.path,
      }));

    if (pageItems.length > 0) {
      nextGroups.push({
        value: "page",
        label: t("Pages"),
        items: pageItems,
      });
    }

    const quickActions: (PaletteItem & { keywords: string[] })[] = [
      {
        id: "action:new-api-key",
        category: "action",
        title: t("New API key"),
        icon: Plus,
        navigateTo: "/api-keys?create=1",
        keywords: ["New API key", "api key", "create", "/api-keys"],
      },
      {
        id: "action:theme-light",
        category: "action",
        title: t("Switch to Light theme"),
        subtitle: theme === "light" ? t("Active") : undefined,
        icon: Sun,
        onSelect: () => setTheme("light"),
        keywords: ["Switch to Light theme", "theme", "light"],
      },
      {
        id: "action:theme-dark",
        category: "action",
        title: t("Switch to Dark theme"),
        subtitle: theme === "dark" ? t("Active") : undefined,
        icon: Moon,
        onSelect: () => setTheme("dark"),
        keywords: ["Switch to Dark theme", "theme", "dark"],
      },
      {
        id: "action:theme-system",
        category: "action",
        title: t("Use System theme"),
        subtitle: theme === "system" ? t("Active") : undefined,
        icon: Monitor,
        onSelect: () => setTheme("system"),
        keywords: ["Use System theme", "theme", "system"],
      },
      {
        id: "action:switch-language",
        category: "action",
        title: t("Switch language"),
        subtitle: locale === "zh-CN" ? "English" : "简体中文",
        icon: Languages,
        onSelect: () => setLocale(locale === "zh-CN" ? "en-US" : "zh-CN"),
        keywords: ["Switch language", "language", "locale", "english", "chinese", "中文"],
      },
      ...(admin
        ? [
            {
              id: "action:onboard-model",
              category: "action" as const,
              title: t("Onboard model"),
              icon: Sparkles,
              navigateTo: "/admin/models/onboarding",
              keywords: ["Onboard model", "model", "onboard", "/admin/models/onboarding"],
            },
            {
              id: "action:reload-control-plane",
              category: "action" as const,
              title: t("Reload control plane"),
              icon: RefreshCw,
              onSelect: () => {
                void reload
                  .mutateAsync()
                  .then(() => {
                    toast.success(t("Control plane reloaded"));
                  })
                  .catch((error: unknown) => {
                    toast.error(error instanceof Error ? error.message : t("Reload failed"));
                  });
              },
              keywords: ["Reload control plane", "reload", "control plane", "system"],
            },
          ]
        : []),
    ];

    const matchingActions: PaletteItem[] = quickActions
      .filter((action) =>
        matchesQuery([action.title, action.subtitle, ...action.keywords], normalizedQuery),
      )
      .map(({ keywords: _keywords, ...action }) => action);

    if (matchingActions.length > 0) {
      nextGroups.push({
        value: "action",
        label: t("Quick actions"),
        items: matchingActions,
      });
    }

    return nextGroups;
  }, [
    providers.data,
    pathname,
    admin,
    isUuid,
    locale,
    normalizedQuery,
    reload,
    search.data,
    setLocale,
    setTheme,
    t,
    theme,
    trimmedQuery,
  ]);

  const executeItem = (item: PaletteItem) => {
    if (item.navigateTo) {
      navigating.current = item.navigateTo !== `${pathname}${locationSearch}`;
      handleOpenChange(false);
      void navigate(item.navigateTo);
      return;
    }
    navigating.current = false;
    handleOpenChange(false);
    item.onSelect?.();
  };

  return (
    <Dialog open={open} onOpenChange={handleOpenChange}>
      <DialogContent
        initialFocus={() => {
          navigating.current = false;
          return input.current;
        }}
        finalFocus={() => !navigating.current}
        showCloseButton={false}
        className="top-[min(15dvh,8rem)] translate-y-0 gap-0 overflow-hidden p-0 sm:max-w-lg"
      >
        <DialogTitle className="sr-only">{t("Command palette")}</DialogTitle>
        <Combobox.Root<PaletteItem>
          items={groups}
          filter={null}
          value={null}
          inputValue={query}
          onInputValueChange={(nextValue, details) => {
            if (details.reason !== "item-press") setQuery(nextValue);
          }}
          inline
          autoHighlight
          isItemEqualToValue={(a, b) => a.id === b.id}
          itemToStringLabel={(item) => item.title}
          onValueChange={(item) => {
            if (item) executeItem(item);
          }}
        >
          <div className="flex items-center gap-2 border-b px-4 py-2">
            <Search aria-hidden="true" className="size-4 shrink-0 text-muted-foreground" />
            <Combobox.Input
              ref={input}
              render={
                <Input className="min-w-0 flex-1 border-0 bg-transparent shadow-none focus-visible:ring-0" />
              }
              aria-label={t("Command palette")}
              placeholder={t("Search pages, entities, or commands…")}
            />
            {isSearchingEntities ? (
              <span
                role="status"
                className="flex shrink-0 items-center gap-1.5 text-xs text-muted-foreground"
              >
                <Spinner className="size-3" />
                <span>{t("Searching…")}</span>
              </span>
            ) : null}
            <DialogClose render={<Button variant="ghost" size="xs" aria-label={t("Close")} />}>
              Esc
            </DialogClose>
          </div>
          <Combobox.Empty className="p-4 text-sm text-muted-foreground empty:p-0">
            {isSearchingEntities ? t("Searching…") : t("No matching pages or commands")}
          </Combobox.Empty>
          <Combobox.List className="max-h-[55dvh] overflow-y-auto overscroll-contain p-1.5 empty:hidden">
            {(group: PaletteGroup) => (
              <Combobox.Group key={group.value} items={group.items} className="mb-1 last:mb-0">
                <Combobox.GroupLabel className="px-3 py-1.5 text-[11px] font-medium tracking-wider text-muted-foreground uppercase">
                  {group.label}
                </Combobox.GroupLabel>
                <Combobox.Collection>
                  {(item: PaletteItem) => (
                    <Combobox.Item
                      key={item.id}
                      value={item}
                      className="group flex cursor-pointer items-center gap-2.5 rounded-md px-3 py-2 text-sm data-highlighted:bg-accent data-highlighted:text-accent-foreground"
                    >
                      <item.icon
                        aria-hidden="true"
                        className="size-4 shrink-0 text-muted-foreground group-data-highlighted:text-accent-foreground"
                      />
                      <div className="flex min-w-0 flex-1 flex-col">
                        <span className="truncate">{item.title}</span>
                        {item.subtitle &&
                        (item.category === "entity" || item.category === "direct") ? (
                          <span
                            className={
                              item.category === "direct"
                                ? "truncate font-mono text-xs text-muted-foreground"
                                : "truncate text-xs text-muted-foreground"
                            }
                            title={item.subtitle}
                          >
                            {item.subtitle}
                          </span>
                        ) : null}
                      </div>
                      {item.badge ? (
                        <Badge variant="secondary" className="shrink-0 text-[10px]">
                          {item.badge}
                        </Badge>
                      ) : item.subtitle &&
                        (item.category === "page" || item.category === "action") ? (
                        <span
                          className="ml-auto max-w-[42%] truncate text-xs text-muted-foreground"
                          title={item.subtitle}
                        >
                          {item.subtitle}
                        </span>
                      ) : null}
                      <CornerDownLeft
                        aria-hidden="true"
                        className="size-3 shrink-0 opacity-0 group-data-highlighted:opacity-70"
                      />
                    </Combobox.Item>
                  )}
                </Combobox.Collection>
              </Combobox.Group>
            )}
          </Combobox.List>
        </Combobox.Root>
      </DialogContent>
    </Dialog>
  );
}
