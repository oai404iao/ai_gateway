import { type ReactNode, useEffect, useRef } from "react";
import { ChevronDown, ChevronUp, Maximize2, X } from "lucide-react";
import { translate } from "@/app/i18n";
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

export interface ContextDrawerProps {
  open: boolean;
  onClose: () => void;
  title: ReactNode;
  subtitle?: ReactNode;
  headerActions?: ReactNode;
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
 */
export function ContextDrawer({
  open,
  onClose,
  title,
  subtitle,
  headerActions,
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
        event.preventDefault();
        onClose();
        return;
      }
      if (isInteractiveInput(event.target)) return;
      if (event.key === "ArrowUp" && hasPrevious && onPrevious) {
        event.preventDefault();
        onPrevious();
      } else if (event.key === "ArrowDown" && hasNext && onNext) {
        event.preventDefault();
        onNext();
      }
    };
    window.addEventListener("keydown", handleKeyDown);
    return () => window.removeEventListener("keydown", handleKeyDown);
  }, [open, isMobile, onClose, hasPrevious, hasNext, onPrevious, onNext]);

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
              disabled={!hasPrevious}
              aria-label={translate("Previous item")}
              title={translate("Previous item")}
              onClick={onPrevious}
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
              disabled={!hasNext}
              aria-label={translate("Next item")}
              title={translate("Next item")}
              onClick={onNext}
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
        aria-label={translate("Close")}
        title={translate("Close")}
        onClick={onClose}
      >
        <X className="size-4" />
      </Button>
    </div>
  );

  if (isMobile) {
    return (
      <Sheet
        open={open}
        onOpenChange={(nextOpen) => {
          if (!nextOpen) onClose();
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
    );
  }

  if (!open) return null;

  return (
    <>
      <div
        aria-hidden="true"
        onClick={onClose}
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
    </>
  );
}
