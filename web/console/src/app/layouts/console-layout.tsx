import { useProviders } from "@/features/admin/providers/api";
import { Suspense, useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { Link, Outlet, useLocation, useNavigate } from "react-router";
import {
  ChevronDown,
  ChevronRight,
  Ellipsis,
  LogOut,
  Monitor,
  Moon,
  PanelLeftClose,
  PanelLeftOpen,
  Search,
  SlidersHorizontal,
  Sun,
  UserRound,
} from "lucide-react";
import { toast } from "sonner";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { Avatar, AvatarFallback } from "@/components/ui/avatar";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuGroup,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Brand } from "@/components/shared/brand";
import { ErrorBoundary } from "@/components/shared/error-boundary";
import { GatewayMark } from "@/components/shared/gateway-mark";
import { LocaleToggle } from "@/components/shared/locale-toggle";
import { RouteFallback } from "@/components/shared/route-fallback";
import { logout } from "@/api/session";
import { useI18n } from "@/app/i18n";
import { useTheme } from "@/app/theme";
import { useIsMobile } from "@/hooks/use-mobile";
import { accountInitials } from "@/lib/account-initials";
import { roleLabel } from "@/lib/permissions";
import { useIntentPrefetch } from "@/lib/route-prefetch";
import { useSession } from "@/lib/use-session";
import {
  accountPages,
  keys,
  logs,
  managementGroups,
  models,
  navPages,
  overview,
  pageMatches,
  services,
  workspace,
  type NavGroup,
  type NavItem,
} from "./nav";
import { PageFinder } from "./page-finder";
import styles from "./console-layout.module.css";

const SIDEBAR_COLLAPSED_KEY = "ai-gateway-console.sidebar-collapsed";

function readCollapsedPreference(): boolean {
  try {
    return window.localStorage.getItem(SIDEBAR_COLLAPSED_KEY) === "true";
  } catch {
    return false;
  }
}

function writeCollapsedPreference(collapsed: boolean): void {
  try {
    window.localStorage.setItem(SIDEBAR_COLLAPSED_KEY, String(collapsed));
  } catch {
    // Ignore storage quota or privacy-mode errors.
  }
}

function isEditableOrDialogTarget(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  if (target.isContentEditable) return true;
  return Boolean(
    target.closest(
      'input, textarea, select, [contenteditable=""], [contenteditable="true"], [role="dialog"], [role="alertdialog"]',
    ),
  );
}

function ThemeToggle() {
  const { theme, setTheme } = useTheme();
  const { t } = useI18n();
  return (
    <DropdownMenu modal={false}>
      <DropdownMenuTrigger
        render={<Button variant="ghost" size="icon" aria-label={t("Toggle theme")} />}
      >
        <Sun className="dark:hidden" />
        <Moon className="hidden dark:block" />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        <DropdownMenuGroup>
          <DropdownMenuRadioGroup
            value={theme}
            onValueChange={(value) => setTheme(value as "light" | "dark" | "system")}
          >
            <DropdownMenuRadioItem value="light">
              <Sun data-icon="inline-start" /> {t("Light")}
            </DropdownMenuRadioItem>
            <DropdownMenuRadioItem value="dark">
              <Moon data-icon="inline-start" /> {t("Dark")}
            </DropdownMenuRadioItem>
            <DropdownMenuRadioItem value="system">
              <Monitor data-icon="inline-start" /> {t("System default")}
            </DropdownMenuRadioItem>
          </DropdownMenuRadioGroup>
        </DropdownMenuGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

function UserMenu() {
  const { user } = useSession();
  const navigate = useNavigate();
  const { t } = useI18n();
  const initials = accountInitials(user?.display_name ?? user?.email ?? "");

  const onLogout = async () => {
    await logout();
    toast.success(t("Signed out"));
    navigate("/login", { replace: true });
  };

  return (
    <DropdownMenu modal={false}>
      <DropdownMenuTrigger
        render={
          <Button
            className={styles.account}
            variant="ghost"
            size="sm"
            aria-label={t("Account menu")}
            title={user?.display_name}
          />
        }
      >
        <Avatar size="sm">
          <AvatarFallback>{initials}</AvatarFallback>
        </Avatar>
        <span className={styles.accountName}>{user?.display_name ?? user?.email}</span>
        <ChevronDown data-icon="inline-end" className="opacity-60" />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-56">
        <DropdownMenuGroup>
          <DropdownMenuLabel>
            <div className="flex flex-col">
              <span className="text-sm font-medium">{user?.display_name}</span>
              <span className="text-xs text-muted-foreground">{user?.email}</span>
              <span className="text-xs text-muted-foreground">
                {user ? roleLabel(user.role) : ""}
              </span>
            </div>
          </DropdownMenuLabel>
        </DropdownMenuGroup>
        <DropdownMenuSeparator />
        <DropdownMenuGroup>
          {accountPages.map((item) => (
            <DropdownMenuItem key={item.path} render={<Link to={item.path} />}>
              <item.icon data-icon="inline-start" /> {t(item.label)}
            </DropdownMenuItem>
          ))}
          <DropdownMenuSeparator />
          <DropdownMenuItem onClick={onLogout}>
            <LogOut data-icon="inline-start" /> {t("Sign out")}
          </DropdownMenuItem>
        </DropdownMenuGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

function PageLink({
  item,
  current,
  label = item.label,
  collapsed = false,
}: {
  item: NavItem;
  current: boolean | "location";
  label?: string;
  collapsed?: boolean;
}) {
  const { t } = useI18n();
  const prefetch = useIntentPrefetch(item.path);
  const text = t(label);
  return (
    <Link
      to={item.path}
      className={styles.navLink}
      aria-current={current === true ? "page" : current || undefined}
      title={collapsed ? text : undefined}
      {...prefetch}
    >
      <item.icon aria-hidden="true" />{" "}
      <span className={collapsed ? "sr-only" : undefined}>{text}</span>
    </Link>
  );
}

function ScopeSwitcher({ managed, collapsed }: { managed: boolean; collapsed: boolean }) {
  const { t } = useI18n();
  const personalPrefetch = useIntentPrefetch(overview.path);
  const adminPrefetch = useIntentPrefetch(models.path);
  const personalLabel = t("Personal");
  const adminLabel = t("Admin");

  return (
    <nav className={styles.scopeSwitcher} aria-label={t("Switch workspace")}>
      <Link
        to={overview.path}
        className={styles.scopeLink}
        aria-current={!managed ? "location" : undefined}
        title={collapsed ? personalLabel : undefined}
        {...personalPrefetch}
      >
        <UserRound aria-hidden="true" />
        <span className={collapsed ? "sr-only" : undefined}>{personalLabel}</span>
      </Link>
      <Link
        to={models.path}
        className={styles.scopeLink}
        aria-current={managed ? "location" : undefined}
        title={collapsed ? adminLabel : undefined}
        {...adminPrefetch}
      >
        <SlidersHorizontal aria-hidden="true" />
        <span className={collapsed ? "sr-only" : undefined}>{adminLabel}</span>
      </Link>
    </nav>
  );
}

function ManagementSections({
  groups,
  pathname,
  collapsed = false,
}: {
  groups: NavGroup[];
  pathname: string;
  collapsed?: boolean;
}) {
  const { t } = useI18n();
  return groups.map((group) => (
    <div key={group.label} className={styles.navSection}>
      <span className={styles.groupLabel}>{t(group.label)}</span>
      {navPages(group.items).map(({ item }) => (
        <PageLink
          key={item.path}
          item={item}
          current={pageMatches(item, pathname)}
          collapsed={collapsed}
        />
      ))}
    </div>
  ));
}

function ManagementNavigation({
  pathname,
  mobile,
  collapsed = false,
}: {
  pathname: string;
  mobile: boolean;
  collapsed?: boolean;
}) {
  const { t } = useI18n();
  const [openPathname, setOpenPathname] = useState<string | null>(null);
  const open = openPathname === pathname;
  const setOpen = (next: boolean) => setOpenPathname(next ? pathname : null);
  const groups = managementGroups(useProviders().data);
  const current = navPages(groups).find(({ item }) => pageMatches(item, pathname));
  const sections = <ManagementSections groups={groups} pathname={pathname} collapsed={collapsed} />;

  return (
    <nav className={styles.local} aria-label={t("Management navigation")}>
      {mobile ? (
        <Collapsible open={open} onOpenChange={setOpen}>
          <CollapsibleTrigger className={styles.browse} aria-label={t("Browse management pages")}>
            <SlidersHorizontal aria-hidden="true" />
            <span>{t(current?.parents[0] ?? "Management")}</span>
            {current && (
              <>
                <ChevronRight aria-hidden="true" />
                <b>{t(current.item.label)}</b>
              </>
            )}
            <ChevronDown aria-hidden="true" />
          </CollapsibleTrigger>
          <CollapsibleContent className={styles.mobileTree}>{sections}</CollapsibleContent>
        </Collapsible>
      ) : (
        sections
      )}
    </nav>
  );
}

export function ConsoleLayout() {
  const { user } = useSession();
  const { pathname } = useLocation();
  const { t } = useI18n();
  const mobile = useIsMobile();
  const [finding, setFinding] = useState(false);
  const [collapsed, setCollapsed] = useState(readCollapsedPreference);
  const main = useRef<HTMLElement>(null);
  const navigation = useRef<HTMLDivElement>(null);
  const previous = useRef(pathname);
  const admin = user?.role === "admin";
  const managed = admin && pathname.startsWith("/admin/");
  const service = services.some((item) => pageMatches(item, pathname));
  const desktopCollapsed = !mobile && collapsed;

  const toggleCollapsed = useCallback(() => {
    setCollapsed((current) => {
      const next = !current;
      writeCollapsedPreference(next);
      return next;
    });
  }, []);

  useLayoutEffect(() => {
    const rail = navigation.current;
    const link = rail?.querySelector('[aria-current="page"]');
    if (!rail || !link) return;
    // Reveal the active item without scrolling the page or taking focus from its content.
    const { top, bottom } = link.getBoundingClientRect();
    const bounds = rail.getBoundingClientRect();
    if (top < bounds.top) rail.scrollTop += top - bounds.top;
    else if (bottom > bounds.bottom) rail.scrollTop += bottom - bounds.bottom;
  }, [pathname, mobile]);

  useLayoutEffect(() => {
    if (previous.current === pathname) return;
    previous.current = pathname;
    setFinding(false);
    if (!main.current?.contains(document.activeElement)) {
      main.current?.focus({ preventScroll: true });
      window.scrollTo(0, 0);
    }
  }, [pathname]);

  useEffect(() => {
    const shortcut = (event: KeyboardEvent) => {
      if (event.repeat || document.querySelector('[role="dialog"], [role="alertdialog"]')) return;
      if (event.key.toLowerCase() === "k" && (event.ctrlKey || event.metaKey)) {
        event.preventDefault();
        setFinding(true);
        return;
      }
      if (
        !mobile &&
        event.key === "[" &&
        !event.ctrlKey &&
        !event.metaKey &&
        !event.altKey &&
        !isEditableOrDialogTarget(event.target)
      ) {
        event.preventDefault();
        toggleCollapsed();
      }
    };
    window.addEventListener("keydown", shortcut);
    return () => window.removeEventListener("keydown", shortcut);
  }, [mobile, toggleCollapsed]);

  const finder = (
    <Button
      className={styles.finder}
      variant={mobile || desktopCollapsed ? "ghost" : "outline"}
      size={mobile || desktopCollapsed ? "icon" : "sm"}
      onClick={() => setFinding(true)}
      aria-label={t("Find page")}
      title={desktopCollapsed ? t("Find page") : undefined}
      aria-haspopup="dialog"
      aria-keyshortcuts="Control+K Meta+K"
    >
      <Search data-icon={mobile || desktopCollapsed ? undefined : "inline-start"} />
      {!mobile && !desktopCollapsed && (
        <>
          {t("Find page")}
          <kbd className={styles.kbd}>
            {/Mac|iPhone|iPad/.test(navigator.platform) ? "⌘ K" : "Ctrl K"}
          </kbd>
        </>
      )}
    </Button>
  );

  const tools = (
    <div className={styles.tools}>
      <UserMenu />
      <LocaleToggle />
      <ThemeToggle />
    </div>
  );

  const mobileServiceNav = service && (
    <nav aria-label={t("Service navigation")} className={styles.services}>
      {services.map((item) => (
        <PageLink item={item} key={item.path} current={pageMatches(item, pathname)} />
      ))}
    </nav>
  );

  const collapseLabel = collapsed ? t("Expand sidebar") : t("Collapse sidebar");

  return (
    <div className={styles.shell} data-collapsed={desktopCollapsed ? "true" : undefined}>
      <a className={styles.skip} href="#gateway-content">
        {t("Skip to content")}
      </a>
      <div className={styles.rail}>
        <header className={styles.header}>
          <Link
            to="/"
            aria-label={t("Gateway home")}
            title={desktopCollapsed ? "AI Gateway" : undefined}
          >
            {desktopCollapsed ? (
              <span className="grid size-7 place-items-center rounded-md bg-primary">
                <GatewayMark className="size-6" />
              </span>
            ) : (
              <Brand compact />
            )}
          </Link>
          {!mobile && (
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              className={styles.collapseButton}
              onClick={toggleCollapsed}
              aria-label={collapseLabel}
              aria-expanded={!collapsed}
              aria-keyshortcuts="["
              title={`${collapseLabel} ([)`}
            >
              {collapsed ? <PanelLeftOpen /> : <PanelLeftClose />}
            </Button>
          )}
          {mobile && (
            <>
              {finder}
              {tools}
            </>
          )}
        </header>
        {!mobile && (
          <>
            {admin && <ScopeSwitcher managed={managed} collapsed={desktopCollapsed} />}
            {finder}
            <div className={styles.navigation} ref={navigation}>
              {managed ? (
                <ManagementNavigation
                  pathname={pathname}
                  mobile={false}
                  collapsed={desktopCollapsed}
                />
              ) : (
                <nav className={styles.workspace} aria-label={t("Console navigation")}>
                  <div className={styles.navSection}>
                    <span className={styles.groupLabel}>{t("Main gateway")}</span>
                    {workspace.map((item) => (
                      <PageLink
                        key={item.path}
                        item={item}
                        current={pageMatches(item, pathname)}
                        collapsed={desktopCollapsed}
                      />
                    ))}
                  </div>
                  <div className={styles.navSection}>
                    <span className={styles.groupLabel}>{t("Status & quotas")}</span>
                    {services.map((item) => (
                      <PageLink
                        key={item.path}
                        item={item}
                        current={pageMatches(item, pathname)}
                        collapsed={desktopCollapsed}
                      />
                    ))}
                  </div>
                </nav>
              )}
            </div>
            {tools}
          </>
        )}
      </div>
      {mobile && (
        <nav className={styles.dock} aria-label={t("Mobile navigation")}>
          {[overview, logs, keys].map((item) => (
            <PageLink key={item.path} item={item} current={pageMatches(item, pathname)} />
          ))}
          <button
            type="button"
            className={styles.navLink}
            onClick={() => setFinding(true)}
            aria-haspopup="dialog"
          >
            <Ellipsis aria-hidden="true" />
            {t("More pages")}
          </button>
        </nav>
      )}
      <div className={styles.stage}>
        {mobile && mobileServiceNav}
        {mobile && managed && <ManagementNavigation pathname={pathname} mobile />}
        <main
          id="gateway-content"
          ref={main}
          tabIndex={-1}
          className="flex min-w-0 flex-col gap-6 outline-none"
        >
          <ErrorBoundary resetKey={pathname}>
            <Suspense fallback={<RouteFallback />}>
              <Outlet />
            </Suspense>
          </ErrorBoundary>
        </main>
      </div>
      <PageFinder admin={admin} open={finding} onOpenChange={setFinding} />
    </div>
  );
}
