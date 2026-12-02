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
  children: ReactNode;
  footer?: ReactNode;
  className?: string;
  ariaLabel?: string;
}

/**
 * Contextual detail drawer inspired by Stripe's ContextView: renders as a sticky,
 * scrollable right-hand split pane on wide screens (keeping list filters unobstructed)
 * and collapses into a Sheet overlay on mobile viewports.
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
  children,
  footer,
  className,
  ariaLabel,
}: ContextDrawerProps) {
  const isMobile = useIsMobile();
  const closeRef = useRef<HTMLButtonElement>(null);
  const wasOpenRef = useRef(false);

  const resolvedAriaLabel = ariaLabel ?? (typeof title === "string" ? title : translate("Details"));
  const showNavigation = Boolean(onPrevious || onNext || positionLabel);

  useEffect(() => {
    if (open && !wasOpenRef.current && !isMobile) {
      closeRef.current?.focus();
    }
    wasOpenRef.current = open;
  }, [open, isMobile]);

  useEffect(() => {
    if (!open || isMobile) return;
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape" && !event.defaultPrevented) {
        event.preventDefault();
        onClose();
      }
    };
    window.addEventListener("keydown", handleKeyDown);
    return () => window.removeEventListener("keydown", handleKeyDown);
  }, [open, isMobile, onClose]);

  const headerControls = (
    <div className="flex shrink-0 items-center gap-1">
      {showNavigation ? (
        <div className="mr-1 flex items-center gap-0.5">
          {positionLabel ? (
            <span className="px-1.5 text-xs tabular-nums text-muted-foreground">
              {positionLabel}
            </span>
          ) : null}
          {onPrevious ? (
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              disabled={!hasPrevious}
              aria-label={translate("Previous item")}
              title={translate("Previous item")}
              onClick={onPrevious}
            >
              <ChevronUp />
            </Button>
          ) : null}
          {onNext ? (
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              disabled={!hasNext}
              aria-label={translate("Next item")}
              title={translate("Next item")}
              onClick={onNext}
            >
              <ChevronDown />
            </Button>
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
          <Maximize2 />
        </NavigationLink>
      ) : null}
      <Button
        ref={closeRef}
        type="button"
        variant="ghost"
        size="icon-sm"
        aria-label={translate("Close")}
        title={translate("Close")}
        onClick={onClose}
      >
        <X />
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
          <SheetHeader className="flex-row items-start justify-between gap-3 border-b px-4 py-3">
            <div className="min-w-0 flex-1">
              <SheetTitle className="truncate">{title}</SheetTitle>
              {subtitle ? (
                <SheetDescription className="mt-0.5 truncate">{subtitle}</SheetDescription>
              ) : null}
            </div>
            {headerControls}
          </SheetHeader>
          <div className="min-h-0 flex-1 overflow-y-auto px-4 py-4">{children}</div>
          {footer ? <SheetFooter className="border-t px-4 py-3">{footer}</SheetFooter> : null}
        </SheetContent>
      </Sheet>
    );
  }

  if (!open) return null;

  return (
    <aside
      aria-label={resolvedAriaLabel}
      className={cn(
        "sticky top-0 flex h-[calc(100dvh-var(--header-height,3.5rem))] max-h-dvh w-full shrink-0 flex-col border-l bg-card/50 lg:w-[26rem] xl:w-[30rem]",
        className,
      )}
    >
      <div className="flex items-start justify-between gap-3 border-b px-4 py-3">
        <div className="min-w-0 flex-1">
          <h2 className="truncate font-heading text-base font-medium text-foreground">{title}</h2>
          {subtitle ? (
            <p className="mt-0.5 truncate text-xs text-muted-foreground">{subtitle}</p>
          ) : null}
        </div>
        {headerControls}
      </div>
      <div className="min-h-0 flex-1 overflow-y-auto px-4 py-4">{children}</div>
      {footer ? <div className="mt-auto border-t px-4 py-3">{footer}</div> : null}
    </aside>
  );
}
