import { type ReactNode, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { ArrowLeft, ChevronDown, ChevronUp, Maximize2, X } from "lucide-react";
import { translate } from "@/app/i18n";
import { ConfirmDialog } from "@/components/shared/confirm-dialog";
import { DrawerGuardContext, type DrawerGuardEntry } from "@/components/shared/drawer-guard";
import { NavigationLink } from "@/components/shared/navigation-link";
import { Button } from "@/components/ui/button";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/ui/sheet";
import { useIsMobile } from "@/hooks/use-mobile";
import { cn } from "@/lib/utils";

export type ContextDrawerSize = "md" | "lg" | "xl";

const DESKTOP_WIDTH_CLASS: Record<ContextDrawerSize, string> = {
  md: "sm:max-w-[32rem]",
  lg: "sm:max-w-[38rem]",
  xl: "sm:max-w-[44rem]",
};

function isInteractiveInput(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  if (target.isContentEditable) return true;
  return Boolean(
    target.closest(
      'input, textarea, select, [contenteditable=""], [contenteditable="true"], [role="combobox"], [role="listbox"]',
    ),
  );
}

function hasOpenOverlay(): boolean {
  if (typeof document === "undefined") return false;
  return Boolean(
    document.querySelector(
      '[data-open][role="alertdialog"], [data-state="open"][role="alertdialog"], [data-open][role="dialog"], [data-state="open"][role="dialog"], [data-open][role="menu"], [data-state="open"][role="menu"], [data-open][role="listbox"], [data-state="open"][role="listbox"]',
    ),
  );
}

export interface ContextDrawerBackAction {
  label: string;
  onClick: () => void;
}

export interface ContextDrawerProps {
  open: boolean;
  onClose: () => void;
  title: ReactNode;
  subtitle?: ReactNode;
  headerActions?: ReactNode;
  backAction?: ContextDrawerBackAction | null;
  /** Optional route to expand the drawer into a full detail page. */
  expandHref?: string;
  onPrevious?: () => void;
  onNext?: () => void;
  hasPrevious?: boolean;
  hasNext?: boolean;
  positionLabel?: string;
  size?: ContextDrawerSize;
  children: ReactNode;
  footer?: ReactNode;
  className?: string;
  ariaLabel?: string;
}

/**
 * Floating inset card drawer: renders as an elevated, rounded floating card anchored
 * to the right edge on desktop (never crushing table columns) and collapses into a
 * full-width Sheet overlay on mobile viewports.
 *
 * Includes built-in dirty/saving guard integration via DrawerGuardContext so Escape,
 * backdrop clicks, Close button, back navigation, and prev/next switching never drop
 * unsaved edits silently.
 */
export function ContextDrawer({
  open,
  onClose,
  title,
  subtitle,
  headerActions,
  backAction,
  expandHref,
  onPrevious,
  onNext,
  hasPrevious = false,
  hasNext = false,
  positionLabel,
  size = "lg",
  children,
  footer,
  className,
  ariaLabel,
}: ContextDrawerProps) {
  const isMobile = useIsMobile();
  const closeRef = useRef<HTMLButtonElement>(null);
  const openerRef = useRef<HTMLElement | null>(null);
  const wasOpenRef = useRef(false);

  const [entries, setEntries] = useState<Map<string, DrawerGuardEntry>>(() => new Map());
  const [pendingAction, setPendingAction] = useState<(() => void) | null>(null);

  const register = useCallback((id: string, entry: DrawerGuardEntry) => {
    setEntries((prev) => {
      const existing = prev.get(id);
      if (existing && existing.dirty === entry.dirty && existing.saving === entry.saving) {
        return prev;
      }
      const next = new Map(prev);
      next.set(id, entry);
      return next;
    });
  }, []);

  const unregister = useCallback((id: string) => {
    setEntries((prev) => {
      if (!prev.has(id)) return prev;
      const next = new Map(prev);
      next.delete(id);
      return next;
    });
  }, []);

  const isDirty = open && Array.from(entries.values()).some((entry) => entry.dirty);
  const isBusy = open && Array.from(entries.values()).some((entry) => entry.saving);

  const runGuarded = useCallback(
    (action: () => void) => {
      if (isBusy) return;
      if (isDirty) {
        setPendingAction(() => action);
        return;
      }
      action();
    },
    [isBusy, isDirty],
  );

  const guardContextValue = useMemo(
    () => ({ register, unregister, runGuarded }),
    [register, unregister, runGuarded],
  );

  const requestClose = useCallback(() => {
    runGuarded(onClose);
  }, [runGuarded, onClose]);

  const requestPrevious = useCallback(() => {
    if (!onPrevious || !hasPrevious) return;
    runGuarded(onPrevious);
  }, [runGuarded, onPrevious, hasPrevious]);

  const requestNext = useCallback(() => {
    if (!onNext || !hasNext) return;
    runGuarded(onNext);
  }, [runGuarded, onNext, hasNext]);

  const requestBack = useCallback(() => {
    if (!backAction) return;
    runGuarded(backAction.onClick);
  }, [runGuarded, backAction]);

  const resolvedAriaLabel = ariaLabel ?? (typeof title === "string" ? title : translate("Details"));
  const showNavigation = Boolean(onPrevious || onNext || positionLabel);

  useEffect(() => {
    if (open && !wasOpenRef.current && !isMobile) {
      openerRef.current =
        document.activeElement instanceof HTMLElement ? document.activeElement : null;
      closeRef.current?.focus();
    } else if (!open && wasOpenRef.current && !isMobile) {
      const opener = openerRef.current;
      openerRef.current = null;
      if (opener?.isConnected) {
        opener.focus();
      }
    }
    wasOpenRef.current = open;
  }, [open, isMobile]);

  useEffect(() => {
    if (!open || isMobile) return;
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.defaultPrevented) return;
      if (event.key === "Escape") {
        if (hasOpenOverlay()) return;
        event.preventDefault();
        requestClose();
        return;
      }
      if (isInteractiveInput(event.target)) return;
      if (event.key === "ArrowUp" && hasPrevious && onPrevious) {
        event.preventDefault();
        requestPrevious();
      } else if (event.key === "ArrowDown" && hasNext && onNext) {
        event.preventDefault();
        requestNext();
      }
    };
    window.addEventListener("keydown", handleKeyDown);
    return () => window.removeEventListener("keydown", handleKeyDown);
  }, [
    open,
    isMobile,
    requestClose,
    hasPrevious,
    hasNext,
    onPrevious,
    onNext,
    requestPrevious,
    requestNext,
  ]);

  const headerControls = (
    <div className="flex shrink-0 items-center gap-1.5">
      {showNavigation ? (
        <div className="flex items-center gap-1 rounded-lg border bg-background/80 p-0.5">
          {onPrevious ? (
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              className="size-6"
              disabled={!hasPrevious || isBusy}
              aria-label={translate("Previous item")}
              title={translate("Previous item")}
              onClick={requestPrevious}
            >
              <ChevronUp className="size-3.5" />
            </Button>
          ) : null}
          {onNext ? (
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              className="size-6"
              disabled={!hasNext || isBusy}
              aria-label={translate("Next item")}
              title={translate("Next item")}
              onClick={requestNext}
            >
              <ChevronDown className="size-3.5" />
            </Button>
          ) : null}
          {positionLabel ? (
            <span className="px-1.5 font-mono text-[11px] tabular-nums text-muted-foreground">
              {positionLabel}
            </span>
          ) : null}
        </div>
      ) : null}
      {headerActions}
      {expandHref ? (
        <NavigationLink
          to={expandHref}
          variant="ghost"
          size="icon-sm"
          aria-label={translate("Open full page")}
          title={translate("Open full page")}
        >
          <Maximize2 className="size-3.5" />
        </NavigationLink>
      ) : null}
      <Button
        ref={closeRef}
        type="button"
        variant="ghost"
        size="icon-sm"
        className="size-7 rounded-lg"
        disabled={isBusy}
        aria-label={translate("Close")}
        title={translate("Close")}
        onClick={requestClose}
      >
        <X className="size-4" />
      </Button>
    </div>
  );

  const discardDialog =
    open && pendingAction !== null ? (
      <ConfirmDialog
        open
        onOpenChange={(nextOpen) => {
          if (!nextOpen) setPendingAction(null);
        }}
        title={translate("Discard unsaved changes?")}
        description={translate("Your edits on this page will be lost.")}
        confirmLabel={translate("Discard changes")}
        confirmDisabled={isBusy}
        destructive
        onConfirm={() => {
          const action = pendingAction;
          setPendingAction(null);
          for (const entry of entries.values()) {
            entry.onBypass?.();
          }
          setEntries(new Map());
          action?.();
        }}
      />
    ) : null;

  const backButton = backAction ? (
    <Button
      type="button"
      variant="ghost"
      size="xs"
      disabled={isBusy}
      className="-ml-2 mb-1.5 h-7 gap-1 px-2 text-xs text-muted-foreground hover:text-foreground"
      onClick={requestBack}
    >
      <ArrowLeft className="size-3.5" />
      {backAction.label}
    </Button>
  ) : null;

  if (isMobile) {
    return (
      <DrawerGuardContext.Provider value={guardContextValue}>
        <Sheet
          open={open}
          onOpenChange={(nextOpen) => {
            if (!nextOpen) requestClose();
          }}
        >
          <SheetContent
            side="right"
            showCloseButton={false}
            aria-label={resolvedAriaLabel}
            className={cn("w-full gap-0 p-0 sm:max-w-lg", className)}
          >
            <SheetHeader className="flex-row items-start justify-between gap-3 border-b bg-muted/30 px-4 py-3.5">
              <div className="min-w-0 flex-1">
                {backButton}
                <SheetTitle className="truncate">{title}</SheetTitle>
                {subtitle ? (
                  <SheetDescription className="mt-0.5 truncate">{subtitle}</SheetDescription>
                ) : null}
              </div>
              {headerControls}
            </SheetHeader>
            <div className="min-h-0 flex-1 overflow-y-auto px-4 py-4">{children}</div>
            {footer ? (
              <SheetFooter className="border-t bg-muted/20 px-4 py-3">{footer}</SheetFooter>
            ) : null}
          </SheetContent>
        </Sheet>
        {discardDialog}
      </DrawerGuardContext.Provider>
    );
  }

  if (!open) return null;

  return (
    <DrawerGuardContext.Provider value={guardContextValue}>
      <div
        aria-hidden="true"
        onClick={requestClose}
        className="fixed inset-0 z-40 bg-black/20 backdrop-blur-[1px] transition-opacity duration-150"
      />
      <aside
        aria-label={resolvedAriaLabel}
        className={cn(
          "fixed inset-y-2.5 right-2.5 z-50 flex w-[calc(100vw-1.25rem)] flex-col overflow-hidden rounded-2xl border border-border/80 bg-card shadow-2xl ring-1 ring-black/5 dark:ring-white/10",
          DESKTOP_WIDTH_CLASS[size],
          className,
        )}
      >
        <div className="flex shrink-0 items-start justify-between gap-3 border-b bg-muted/35 px-5 py-4">
          <div className="min-w-0 flex-1">
            {backButton}
            <h2 className="truncate font-heading text-base font-semibold tracking-tight text-foreground">
              {title}
            </h2>
            {subtitle ? (
              <p className="mt-0.5 truncate text-xs text-muted-foreground">{subtitle}</p>
            ) : null}
          </div>
          {headerControls}
        </div>
        <div className="min-h-0 flex-1 overflow-y-auto px-5 py-4">{children}</div>
        {footer ? (
          <div className="mt-auto shrink-0 border-t bg-muted/25 px-5 py-3">{footer}</div>
        ) : null}
      </aside>
      {discardDialog}
    </DrawerGuardContext.Provider>
  );
}
